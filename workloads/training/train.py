"""Workload A: a small CNN on a CIFAR-10 subset, on CPU, with checkpoints.

What it is: a 2-conv-layer CNN trained on 5,000 CIFAR-10 images (500 per
class) and evaluated on 1,000 (see prepare_data.py). It exists to exercise
the platform (checkpoint, resume after node loss, records), not to set an
accuracy record; its numbers are not comparable with full CIFAR-10 results.

Platform contract (environment, set by the controller):
  NEXUS_ATTEMPT          attempt number, from 1
  NEXUS_CHECKPOINT_DIR   per-job checkpoint directory (shared storage)
  NEXUS_SIMULATED_GPUS   simulated device count (ignored: training is CPU)
Workload settings: EPOCHS (5), BATCH_SIZE (64), LR (0.01), SEED (0),
  THREADS (1), DATA (/data/cifar10-subset.npz),
  CRASH_AT_EPOCH / CRASH_ON_ATTEMPT: exit with code 3 right after saving
  that epoch's checkpoint on that attempt (failure tests only).

On exit it writes {"resumedFromEpoch", "lastEpoch", "metrics"} as JSON to
/dev/termination-log, which the controller copies into the AIJob status.
"""

import json
import os
import sys
import time

import numpy as np
import torch
from torch import nn

import checkpoint

TERMINATION_LOG = os.environ.get("TERMINATION_LOG", "/dev/termination-log")


class SmallCNN(nn.Module):
    def __init__(self):
        super().__init__()
        self.features = nn.Sequential(
            nn.Conv2d(3, 16, 3, padding=1), nn.ReLU(), nn.MaxPool2d(2),   # 16x16
            nn.Conv2d(16, 32, 3, padding=1), nn.ReLU(), nn.MaxPool2d(2),  # 8x8
        )
        self.head = nn.Sequential(nn.Flatten(), nn.Linear(32 * 8 * 8, 64), nn.ReLU(), nn.Linear(64, 10))

    def forward(self, x):
        return self.head(self.features(x))


def env_int(name, default):
    v = os.environ.get(name, "")
    return int(v) if v else default


def log(msg):
    print(msg, flush=True)


def load_data(path):
    d = np.load(path)
    def prep(x):
        return torch.from_numpy(x.astype(np.float32) / 255.0)
    return prep(d["x_train"]), torch.from_numpy(d["y_train"]), prep(d["x_test"]), torch.from_numpy(d["y_test"])


def evaluate(model, x, y, batch=500):
    model.eval()
    correct = 0
    with torch.no_grad():
        for i in range(0, len(x), batch):
            correct += (model(x[i:i + batch]).argmax(1) == y[i:i + batch]).sum().item()
    return correct / len(x)


def write_termination(resumed, last_epoch, metrics):
    msg = {"resumedFromEpoch": resumed, "lastEpoch": last_epoch,
           "metrics": {k: round(v, 4) for k, v in metrics.items()}}
    try:
        with open(TERMINATION_LOG, "w") as f:
            json.dump(msg, f)
    except OSError:
        pass  # running outside Kubernetes
    log("result " + json.dumps(msg))


def train(epochs, attempt, ckpt_dir, data_path, batch_size=64, lr=0.01, seed=0,
          crash_at_epoch=0, crash_on_attempt=0):
    torch.manual_seed(seed + attempt)  # a resumed attempt does not replay the same shuffles
    xtr, ytr, xte, yte = load_data(data_path)
    model = SmallCNN()
    opt = torch.optim.SGD(model.parameters(), lr=lr, momentum=0.9)
    loss_fn = nn.CrossEntropyLoss()

    resumed = None
    start = 1
    if ckpt_dir:
        r = checkpoint.latest(ckpt_dir, attempt, load_fn=lambda f: torch.load(f, weights_only=False), log=log)
        if r:
            model.load_state_dict(r.state["model"])
            opt.load_state_dict(r.state["optimizer"])
            resumed, start = r.epoch, r.epoch + 1
            log(f"resumed from attempt {r.attempt} epoch {r.epoch} ({r.path})")
    log(f"attempt {attempt}: training epochs {start}..{epochs} on {len(xtr)} images")

    last, metrics = resumed, {}
    for epoch in range(start, epochs + 1):
        t0 = time.monotonic()
        model.train()
        perm = torch.randperm(len(xtr))
        total, n = 0.0, 0
        for i in range(0, len(xtr), batch_size):
            idx = perm[i:i + batch_size]
            opt.zero_grad()
            loss = loss_fn(model(xtr[idx]), ytr[idx])
            loss.backward()
            opt.step()
            total += loss.item() * len(idx)
            n += len(idx)
        acc = evaluate(model, xte, yte)
        metrics = {"train_loss": total / n, "test_accuracy": acc}
        if ckpt_dir:
            checkpoint.save(ckpt_dir, attempt, epoch,
                            {"epoch": epoch, "model": model.state_dict(), "optimizer": opt.state_dict()},
                            save_fn=torch.save)
        last = epoch
        log(f"epoch {epoch}/{epochs} train_loss={total / n:.4f} test_accuracy={acc:.4f} seconds={time.monotonic() - t0:.1f}")
        if crash_at_epoch == epoch and crash_on_attempt == attempt:
            log(f"CRASH_AT_EPOCH={epoch} on attempt {attempt}: exiting with code 3 (failure test)")
            write_termination(resumed, last, metrics)
            sys.exit(3)

    if not metrics:  # resumed from the final epoch: just evaluate
        metrics = {"test_accuracy": evaluate(model, xte, yte)}
    write_termination(resumed, last, metrics)
    return resumed, last, metrics


def main():
    torch.set_num_threads(env_int("THREADS", 1))
    train(
        epochs=env_int("EPOCHS", 5),
        attempt=env_int("NEXUS_ATTEMPT", 1),
        ckpt_dir=os.environ.get("NEXUS_CHECKPOINT_DIR", ""),
        data_path=os.environ.get("DATA", "/data/cifar10-subset.npz"),
        batch_size=env_int("BATCH_SIZE", 64),
        lr=float(os.environ.get("LR", "0.01")),
        seed=env_int("SEED", 0),
        crash_at_epoch=env_int("CRASH_AT_EPOCH", 0),
        crash_on_attempt=env_int("CRASH_ON_ATTEMPT", 0),
    )


if __name__ == "__main__":
    main()
