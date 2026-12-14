# Workload A: small CNN on a CIFAR-10 subset, CPU only.
# The data file is built on the host first: python prepare_data.py
FROM python:3.11-slim
ENV PYTHONUNBUFFERED=1 LANG=C.UTF-8
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir -r /tmp/requirements.txt
WORKDIR /app
COPY checkpoint.py train.py ./
COPY data/cifar10-subset.npz /data/cifar10-subset.npz
# Runs as root: the simulated shared storage is a hostPath volume, and the
# subPath directory the kubelet creates for each job is owned by root.
CMD ["python", "train.py"]
