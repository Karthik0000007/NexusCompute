"""End-to-end training tests on random data. Skipped where PyTorch is not
installed (CI installs only the light dependencies)."""

import json

import numpy as np
import pytest

torch = pytest.importorskip("torch")
import train  # noqa: E402


@pytest.fixture
def data(tmp_path):
    rng = np.random.default_rng(0)
    path = tmp_path / "data.npz"
    np.savez(path, x_train=rng.integers(0, 255, (64, 3, 32, 32), dtype=np.uint8), y_train=rng.integers(0, 10, 64),
             x_test=rng.integers(0, 255, (32, 3, 32, 32), dtype=np.uint8), y_test=rng.integers(0, 10, 32))
    return str(path)


def test_resume_after_crash_continues_from_checkpoint(tmp_path, data, monkeypatch):
    term = tmp_path / "termination-log"
    monkeypatch.setattr(train, "TERMINATION_LOG", str(term))
    ckpt = str(tmp_path / "ckpt")

    # Attempt 1 crashes right after epoch 2's checkpoint.
    with pytest.raises(SystemExit) as e:
        train.train(epochs=4, attempt=1, ckpt_dir=ckpt, data_path=data, crash_at_epoch=2, crash_on_attempt=1)
    assert e.value.code == 3
    msg = json.loads(term.read_text())
    assert msg["lastEpoch"] == 2 and msg["resumedFromEpoch"] is None

    # Attempt 2 resumes from epoch 2 and finishes.
    resumed, last, metrics = train.train(epochs=4, attempt=2, ckpt_dir=ckpt, data_path=data,
                                         crash_at_epoch=2, crash_on_attempt=1)
    assert (resumed, last) == (2, 4)
    msg = json.loads(term.read_text())
    assert msg == {"resumedFromEpoch": 2, "lastEpoch": 4, "metrics": msg["metrics"]}
    assert set(msg["metrics"]) == {"train_loss", "test_accuracy"}


def test_without_checkpoint_dir(tmp_path, data, monkeypatch):
    monkeypatch.setattr(train, "TERMINATION_LOG", str(tmp_path / "t"))
    resumed, last, _ = train.train(epochs=1, attempt=1, ckpt_dir="", data_path=data)
    assert (resumed, last) == (None, 1)
