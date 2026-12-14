"""Workload B: batch classification of Japanese text.

Trains the bigram classifier on data/train.tsv, classifies every line of
data/eval.tsv (or INPUT), and logs one Japanese line per item. The logs are
the test: `nexusctl logs` must show them byte for byte. On exit it writes
{"metrics": {...}} to /dev/termination-log.
"""

import json
import os
import sys

from classifier import NaiveBayes, read_tsv

HERE = os.path.dirname(os.path.abspath(__file__))
TERMINATION_LOG = os.environ.get("TERMINATION_LOG", "/dev/termination-log")


def run(train_path, input_path, out=sys.stdout):
    model = NaiveBayes().fit(read_tsv(train_path))
    rows = read_tsv(input_path)
    print(f"分類を開始します: {len(rows)} 件（ラベル: {'、'.join(model.labels)}）", file=out, flush=True)
    correct = 0
    for i, (label, text) in enumerate(rows, 1):
        pred, scores = model.predict(text)
        ok = pred == label
        correct += ok
        mark = "○" if ok else "×"
        print(f"[{i}/{len(rows)}] {mark} 予測={pred} 正解={label} 確率={scores[pred]:.2f} 「{text}」", file=out, flush=True)
    acc = correct / len(rows)
    print(f"完了しました: 正解率 {acc:.2f}（{correct}/{len(rows)}）", file=out, flush=True)
    return {"accuracy": acc, "items": float(len(rows))}


def main():
    # Make sure stdout is UTF-8 whatever the image's locale is.
    sys.stdout.reconfigure(encoding="utf-8")
    metrics = run(os.environ.get("TRAIN", os.path.join(HERE, "data", "train.tsv")),
                  os.environ.get("INPUT", os.path.join(HERE, "data", "eval.tsv")))
    try:
        with open(TERMINATION_LOG, "w") as f:
            json.dump({"metrics": {k: round(v, 4) for k, v in metrics.items()}}, f)
    except OSError:
        pass


if __name__ == "__main__":
    main()
