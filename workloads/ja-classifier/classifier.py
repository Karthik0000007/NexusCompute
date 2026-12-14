"""A character-bigram multinomial Naive Bayes classifier for short Japanese
text, in plain Python (no dependencies).

Why this model: the point of workload B is to carry Japanese text through
the platform end to end (inputs, logs, results, a served API), not to
compete on accuracy. Japanese has no spaces between words; character
bigrams need no tokenizer or dictionary and still separate the four topics
of the small dataset in data/ (written for this project). ADR-0011 records
the choice.
"""

import math
import unicodedata
from collections import Counter, defaultdict

BOS, EOS = "\x02", "\x03"


def normalize(text):
    # NFKC folds full-width ASCII and half-width kana into one form.
    return unicodedata.normalize("NFKC", text).strip()


def bigrams(text):
    s = BOS + normalize(text) + EOS
    return [s[i:i + 2] for i in range(len(s) - 1)]


def read_tsv(path):
    rows = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.rstrip("\n")
            if not line or line.startswith("#"):
                continue
            label, text = line.split("\t", 1)
            rows.append((label, text))
    return rows


class NaiveBayes:
    def __init__(self, alpha=1.0):
        self.alpha = alpha
        self.labels = []
        self.prior = {}
        self.counts = {}
        self.totals = {}
        self.vocab = set()

    def fit(self, rows):
        docs = Counter(label for label, _ in rows)
        counts = defaultdict(Counter)
        for label, text in rows:
            counts[label].update(bigrams(text))
        self.labels = sorted(docs)
        n = sum(docs.values())
        self.prior = {lab: math.log(docs[lab] / n) for lab in self.labels}
        self.counts = {lab: counts[lab] for lab in self.labels}
        self.totals = {lab: sum(counts[lab].values()) for lab in self.labels}
        self.vocab = set().union(*counts.values())
        return self

    def scores(self, text):
        """Probability of each label (softmax of the log scores)."""
        v = len(self.vocab)
        logp = {}
        for lab in self.labels:
            c, t = self.counts[lab], self.totals[lab]
            logp[lab] = self.prior[lab] + sum(math.log((c[g] + self.alpha) / (t + self.alpha * v)) for g in bigrams(text))
        top = max(logp.values())
        exp = {lab: math.exp(s - top) for lab, s in logp.items()}
        z = sum(exp.values())
        return {lab: exp[lab] / z for lab in self.labels}

    def predict(self, text):
        s = self.scores(text)
        # Ties go to the label that sorts first, so results are deterministic.
        return max(sorted(s), key=lambda lab: s[lab]), s
