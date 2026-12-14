import io
import json
import os

import pytest

import batch
from classifier import NaiveBayes, bigrams, normalize, read_tsv

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TRAIN = os.path.join(HERE, "data", "train.tsv")
EVAL = os.path.join(HERE, "data", "eval.tsv")


def test_bigrams_and_normalization():
    assert bigrams("雨") == ["\x02雨", "雨\x03"]
    assert normalize("ＧＰＵ　") == "GPU"  # full-width letters and space


def test_eval_is_held_out():
    train = {t for _, t in read_tsv(TRAIN)}
    assert not train & {t for _, t in read_tsv(EVAL)}


def test_accuracy_on_held_out_set():
    # A regression guard on this small dataset, not a quality claim.
    model = NaiveBayes().fit(read_tsv(TRAIN))
    rows = read_tsv(EVAL)
    acc = sum(model.predict(t)[0] == lab for lab, t in rows) / len(rows)
    assert acc >= 0.8, acc


def test_scores_are_probabilities():
    _, s = NaiveBayes().fit(read_tsv(TRAIN)).predict("明日は晴れるでしょう")
    assert abs(sum(s.values()) - 1) < 1e-9


def test_batch_logs_japanese_and_writes_metrics(tmp_path, monkeypatch):
    out = io.StringIO()
    metrics = batch.run(TRAIN, EVAL, out=out)
    text = out.getvalue()
    assert text.startswith("分類を開始します: 20 件")
    assert "完了しました: 正解率" in text
    assert metrics["items"] == 20

    term = tmp_path / "term"
    monkeypatch.setattr(batch, "TERMINATION_LOG", str(term))
    monkeypatch.setenv("TRAIN", TRAIN)
    monkeypatch.setenv("INPUT", EVAL)
    batch.main()
    assert set(json.loads(term.read_text())["metrics"]) == {"accuracy", "items"}


def test_serving_api():
    pytest.importorskip("fastapi")
    pytest.importorskip("httpx")
    from fastapi.testclient import TestClient

    import serve

    c = TestClient(serve.app)
    assert c.get("/healthz").json() == {"status": "ok"}
    r = c.post("/classify", json={"text": "午後から雨が降るでしょう"})
    assert r.status_code == 200
    assert r.json()["label"] == "天気"
    assert "天気".encode() in r.content  # UTF-8 characters, not \u escapes
    assert c.post("/classify", json={"text": ""}).status_code == 422
