"""Build the CIFAR-10 subset that the training image bakes in.

Downloads the CIFAR-10 python archive once (about 163 MB) and writes a
balanced, seeded subset: 5,000 training images (500 per class) and 1,000
test images (100 per class) to data/cifar10-subset.npz (about 18 MB).
The subset is a deliberate size cut for CPU training in kind on an 8 GB
laptop; results on it are not comparable with full CIFAR-10 numbers.

Source: Krizhevsky, "Learning Multiple Layers of Features from Tiny
Images", 2009, https://www.cs.toronto.edu/~kriz/cifar.html
The data is not committed to the repository.

Usage: python prepare_data.py [--cache DIR]
"""

import argparse
import hashlib
import io
import os
import pickle
import tarfile
import urllib.request

import numpy as np

URL = "https://www.cs.toronto.edu/~kriz/cifar-10-python.tar.gz"
ARCHIVE_MD5 = "c58f30108f718f92721af3b95e74349a"  # published on the CIFAR page
SEED = 20261214
TRAIN_PER_CLASS = 500
TEST_PER_CLASS = 100


def download(cache_dir):
    os.makedirs(cache_dir, exist_ok=True)
    path = os.path.join(cache_dir, "cifar-10-python.tar.gz")
    if not os.path.exists(path):
        print(f"downloading {URL}")
        tmp = path + ".part"
        urllib.request.urlretrieve(URL, tmp)
        os.replace(tmp, path)
    md5 = hashlib.md5(open(path, "rb").read()).hexdigest()
    if md5 != ARCHIVE_MD5:
        raise SystemExit(f"checksum mismatch for {path}: {md5}")
    return path


def load_batches(archive, names):
    xs, ys = [], []
    with tarfile.open(archive, "r:gz") as tar:
        for name in names:
            member = tar.extractfile(f"cifar-10-batches-py/{name}")
            d = pickle.load(io.BytesIO(member.read()), encoding="bytes")
            xs.append(d[b"data"])
            ys.extend(d[b"labels"])
    return np.concatenate(xs), np.array(ys, dtype=np.int64)


def balanced(x, y, per_class, rng):
    idx = np.concatenate([rng.choice(np.flatnonzero(y == c), per_class, replace=False) for c in range(10)])
    rng.shuffle(idx)
    return x[idx].reshape(-1, 3, 32, 32), y[idx]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cache", default=os.path.join(os.path.expanduser("~"), ".cache", "nexus"))
    ap.add_argument("--out", default=os.path.join(os.path.dirname(__file__), "data", "cifar10-subset.npz"))
    args = ap.parse_args()

    archive = download(args.cache)
    rng = np.random.default_rng(SEED)
    xtr, ytr = load_batches(archive, [f"data_batch_{i}" for i in range(1, 6)])
    xte, yte = load_batches(archive, ["test_batch"])
    xtr, ytr = balanced(xtr, ytr, TRAIN_PER_CLASS, rng)
    xte, yte = balanced(xte, yte, TEST_PER_CLASS, rng)

    os.makedirs(os.path.dirname(args.out), exist_ok=True)
    np.savez_compressed(args.out, x_train=xtr, y_train=ytr, x_test=xte, y_test=yte)
    digest = hashlib.sha256(open(args.out, "rb").read()).hexdigest()
    print(f"wrote {args.out}: train {xtr.shape}, test {xte.shape}, sha256 {digest}")


if __name__ == "__main__":
    main()
