"""Workload C: the bigram classifier as an HTTP service (FastAPI).

  GET  /healthz              -> {"status": "ok"}
  POST /classify {"text": s} -> {"label": "天気", "scores": {...}}

JSON responses are UTF-8 and keep Japanese as characters (not \\u escapes).
Runs as the OnlineInference AIJob's Deployment; PORT defaults to 8000.
"""

import os

from fastapi import FastAPI
from pydantic import BaseModel, Field

from classifier import NaiveBayes, read_tsv

HERE = os.path.dirname(os.path.abspath(__file__))
model = NaiveBayes().fit(read_tsv(os.environ.get("TRAIN", os.path.join(HERE, "data", "train.tsv"))))
app = FastAPI(title="nexus ja-classifier")


class Request(BaseModel):
    text: str = Field(min_length=1, max_length=2000)


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


@app.post("/classify")
def classify(req: Request):
    label, scores = model.predict(req.text)
    return {"label": label, "scores": {k: round(v, 4) for k, v in scores.items()}}


if __name__ == "__main__":
    import uvicorn

    uvicorn.run(app, host="0.0.0.0", port=int(os.environ.get("PORT", "8000")), log_level="info")
