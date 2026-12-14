import os

import pytest

import checkpoint


def test_round_trip(tmp_path):
    path = checkpoint.save(str(tmp_path), attempt=1, epoch=2, state={"epoch": 2, "w": [1, 2, 3]})
    assert path.endswith(os.path.join("attempt-1", "epoch-2.pt"))
    r = checkpoint.latest(str(tmp_path), current_attempt=2)
    assert (r.attempt, r.epoch, r.state["w"]) == (1, 2, [1, 2, 3])


def test_no_temp_file_left(tmp_path):
    checkpoint.save(str(tmp_path), 1, 1, {"epoch": 1})
    assert os.listdir(tmp_path / "attempt-1") == ["epoch-1.pt"]


def test_state_epoch_must_match(tmp_path):
    with pytest.raises(ValueError):
        checkpoint.save(str(tmp_path), 1, 3, {"epoch": 2})


def test_corrupt_checkpoint_is_skipped(tmp_path):
    checkpoint.save(str(tmp_path), 1, 1, {"epoch": 1})
    checkpoint.save(str(tmp_path), 1, 2, {"epoch": 2})
    # Simulate a torn write of epoch 3 (a real crash leaves a .tmp file;
    # a damaged disk could leave this).
    (tmp_path / "attempt-1" / "epoch-3.pt").write_bytes(b"\x80\x04garbage")
    logs = []
    r = checkpoint.latest(str(tmp_path), 2, log=logs.append)
    assert r.epoch == 2
    assert any("epoch-3" in line for line in logs)


def test_mismatched_epoch_is_skipped(tmp_path):
    checkpoint.save(str(tmp_path), 1, 1, {"epoch": 1})
    import pickle
    with open(tmp_path / "attempt-1" / "epoch-2.pt", "wb") as f:
        pickle.dump({"epoch": 7}, f)
    assert checkpoint.latest(str(tmp_path), 2).epoch == 1


def test_fencing_ignores_current_and_newer_attempts(tmp_path):
    # attempt 2 is running now. A late write from attempt 1 (whose node came
    # back) lands in attempt-1; attempt 3's directory must never be read by
    # attempt 2, and attempt 2's own directory is not a resume source.
    checkpoint.save(str(tmp_path), 1, 3, {"epoch": 3})
    checkpoint.save(str(tmp_path), 2, 5, {"epoch": 5})
    checkpoint.save(str(tmp_path), 3, 9, {"epoch": 9})
    r = checkpoint.latest(str(tmp_path), current_attempt=2)
    assert (r.attempt, r.epoch) == (1, 3)


def test_newest_attempt_wins(tmp_path):
    # Attempt 2 resumed from attempt 1's epoch 3 and reached epoch 4 before
    # failing; attempt 3 must resume from attempt 2.
    checkpoint.save(str(tmp_path), 1, 3, {"epoch": 3})
    checkpoint.save(str(tmp_path), 2, 4, {"epoch": 4})
    r = checkpoint.latest(str(tmp_path), current_attempt=3)
    assert (r.attempt, r.epoch) == (2, 4)


def test_empty_or_missing_dir(tmp_path):
    assert checkpoint.latest(str(tmp_path / "nope"), 1) is None
    assert checkpoint.latest(str(tmp_path), 1) is None
