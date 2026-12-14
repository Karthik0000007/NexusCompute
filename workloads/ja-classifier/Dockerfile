# Workloads B (batch.py) and C (serve.py): one image, two entry points.
FROM python:3.11-slim
ENV PYTHONUNBUFFERED=1 PYTHONIOENCODING=utf-8 LANG=C.UTF-8
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir -r /tmp/requirements.txt
WORKDIR /app
COPY classifier.py batch.py serve.py ./
COPY data/ ./data/
USER 65532:65532
CMD ["python", "batch.py"]
