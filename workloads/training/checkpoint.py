"""Checkpoints with atomic writes and attempt fencing (FAILURE_MODEL §6).

Layout under the checkpoint directory (NEXUS_CHECKPOINT_DIR):

    attempt-<n>/epoch-<k>.pt

* Atomic: each checkpoint is written to a temporary file in the same
  directory, flushed, fsync'ed and renamed, so a checkpoint is complete or
  absent. A crash mid-write leaves only a *.tmp file, which is ignored.
* Fencing: attempt n writes only under attempt-<n>/ and resumes only from
  attempts below n. An old attempt that keeps running after its node came
  back (seen in the spike) can only write into its own directory, which no
  newer attempt reads from.
* Validation: a checkpoint is used only if it loads and the epoch stored
  inside matches the epoch in its filename; otherwise the next older one is
  tried.

The module does not depend on PyTorch: save_fn and load_fn are passed in
(torch.save/torch.load in train.py, pickle in the tests).
"""

import os
import pickle
import re
from dataclasses import dataclass
from typing import Any, Callable, Optional

_ATTEMPT_RE = re.compile(r"^attempt-(\d+)$")
_EPOCH_RE = re.compile(r"^epoch-(\d+)\.pt$")


def _pickle_save(state, f):
    pickle.dump(state, f)


def _pickle_load(f):
    return pickle.load(f)


@dataclass
class Resume:
    attempt: int
    epoch: int
    path: str
    state: Any


def attempt_dir(root: str, attempt: int) -> str:
    return os.path.join(root, f"attempt-{attempt}")


def save(root: str, attempt: int, epoch: int, state: dict,
         save_fn: Callable[[Any, Any], None] = _pickle_save) -> str:
    """Atomically write state (which must contain "epoch") for this attempt."""
    if state.get("epoch") != epoch:
        raise ValueError("state['epoch'] must equal epoch")
    d = attempt_dir(root, attempt)
    os.makedirs(d, exist_ok=True)
    final = os.path.join(d, f"epoch-{epoch}.pt")
    tmp = final + f".{os.getpid()}.tmp"
    with open(tmp, "wb") as f:
        save_fn(state, f)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, final)
    _fsync_dir(d)
    return final


def _fsync_dir(d: str) -> None:
    # Make the rename itself durable. Not supported on Windows; the
    # workload runs on Linux.
    if not hasattr(os, "O_DIRECTORY"):
        return
    fd = os.open(d, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def candidates(root: str, current_attempt: int):
    """Checkpoints this attempt may resume from, best first: attempts below
    current_attempt from the highest down, and epochs from the highest down
    within each attempt."""
    if not os.path.isdir(root):
        return []
    attempts = []
    for name in os.listdir(root):
        m = _ATTEMPT_RE.match(name)
        if m and int(m.group(1)) < current_attempt:
            attempts.append(int(m.group(1)))
    out = []
    for a in sorted(attempts, reverse=True):
        d = attempt_dir(root, a)
        epochs = sorted((int(m.group(1)) for m in map(_EPOCH_RE.match, os.listdir(d)) if m), reverse=True)
        out.extend((a, e, os.path.join(d, f"epoch-{e}.pt")) for e in epochs)
    return out


def latest(root: str, current_attempt: int,
           load_fn: Callable[[Any], Any] = _pickle_load,
           log: Callable[[str], None] = print) -> Optional[Resume]:
    """The newest valid checkpoint from an earlier attempt, or None.

    Note the order: an older attempt can hold a higher epoch than a newer
    one only if the newer one resumed from it and then failed early; taking
    the newest attempt first is still correct because its epochs continue
    from the older one's.
    """
    for attempt, epoch, path in candidates(root, current_attempt):
        try:
            with open(path, "rb") as f:
                state = load_fn(f)
        except Exception as e:  # corrupt or truncated file
            log(f"skipping unreadable checkpoint {path}: {type(e).__name__}")
            continue
        if not isinstance(state, dict) or state.get("epoch") != epoch:
            log(f"skipping checkpoint {path}: stored epoch does not match its name")
            continue
        return Resume(attempt=attempt, epoch=epoch, path=path, state=state)
    return None
