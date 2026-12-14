# ADR-0011: Workload choices for an 8 GB laptop

Status: Accepted, 14 Dec 2026

**Context.** The platform needs three real workloads to prove its features in kind: a training job that checkpoints and resumes (Workload A), a batch job that produces Japanese text (Workload B), and an online service (Workload C). Everything runs on CPU inside a 3-node kind cluster that shares a 4.8 GiB Docker VM with other projects. The kind nodes have no GPU; GPUs are simulated extended resources (ADR-0007, README). The original plan named ResNet18 on full CIFAR-10 and a Japanese transformer model.

**Options.**
1. Follow the original plan: ResNet18 on full CIFAR-10, a pretrained Japanese transformer (for example a BERT variant) for B and C.
2. Smaller real models: a small CNN on a fixed CIFAR-10 subset; a character-bigram Naive Bayes classifier on a small Japanese dataset written for the project.
3. Synthetic workloads that only sleep and print.

**Decision.** Option 2.

- **Workload A, training.** A 2-convolution CNN (`workloads/training/train.py`) on a fixed CIFAR-10 subset: 500 training and 100 test images per class (5,000 and 1,000), drawn with seed 20261214 by `prepare_data.py` and baked into the image (sha256 `1cae5c4f…`). 5 epochs on 1 CPU thread took 35 s in kind once the Pod was running (14 Dec 2026), reaching a test accuracy of 0.37. Accuracy numbers from it are **not comparable** with published full CIFAR-10 results, and the README says so.
- **Checkpoints.** One file per epoch at `/ckpt/attempt-<n>/epoch-<k>.pt`, written atomically: temporary file, `fsync`, `rename`, `fsync` of the directory. A resumed attempt reads only attempts *below* its own number, newest first, and skips corrupt files. The attempt number is a fencing token: the spike showed that a Pod on a recovered node keeps writing for about 35 s after its replacement started (FAILURE_MODEL §5), and those late writes land in a folder the new attempt never reads.
- **Simulated shared storage.** `/ckpt` is a static `hostPath` PersistentVolume backed by one host directory that kind mounts into both workers. It behaves like shared storage for the node-loss test, but it is one disk on one laptop, and the README calls it "simulated shared storage". Because hostPath directories are owned by root, the training container runs as root. The batch and serving containers run as UID 65532.
- **Workloads B and C, Japanese.** A character-bigram multinomial Naive Bayes classifier with NFKC normalisation (`workloads/ja-classifier/classifier.py`). Its data is 4 classes × 12 training sentences and 4 × 5 held-out sentences (天気, スポーツ, 料理, 技術), **written for this project**, not taken from a public corpus. B (`batch.py`) classifies the held-out set and logs one Japanese line per item. C (`serve.py`) is a FastAPI service with `/classify` and `/healthz`. Both share one directory and one image because they share the model; the plan had listed two directories.
- **Images.** CPU-only PyTorch wheels from the PyTorch index keep the training image at 1.08 GB; the classifier image is 152 MB. Images are built locally and loaded into the workers with `kind load`; no registry is involved.

**Alternatives rejected.**
- *Option 1* does not fit: ResNet18 on 50,000 images takes hours per epoch on a shared laptop CPU, and a transformer image plus weights adds 1–2 GB per node and several hundred MB of RAM per Pod. A failure test that needs several runs of several epochs would not finish in the time available.
- *Option 3* proves nothing about checkpoint correctness, termination messages or UTF-8 handling: a sleeping job cannot lose an epoch.

**Cost.**
- The models are toys. They show that the platform runs, fences, resumes and records real training; they say nothing about model quality.
- The Japanese dataset is tiny and has not been reviewed by a native speaker. It exercises UTF-8 end to end, which is its purpose, and is listed with the other text awaiting native review.
- Serving performance (Experiment E) is not measured.

**Consequences.** `make e2e` proves, in kind: training to the last epoch with one record row; Japanese log lines byte-identical between the host, `kubectl logs` and `nexusctl logs`; and a Japanese label returned through the serving Service. The node-loss resume test (M5) relies on the attempt-fenced checkpoint layout above.
