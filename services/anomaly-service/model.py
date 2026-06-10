"""LSTM-автоэнкодер для обнаружения аномалий во временных рядах метрик.

Принцип работы:
1. При старте сервиса модель обучается на синтетических "нормальных"
   последовательностях (плавные изменения нагрузки с небольшим шумом).
2. Для входной серии считается ошибка реконструкции (MSE).
3. Чем хуже модель восстановила серию, тем менее "нормально" она выглядит.
   Confidence — сигмоида от ошибки относительно откалиброванного порога.
"""

import math
import os
import random

import numpy as np
import torch
import torch.nn as nn

SEQ_LEN = int(os.getenv("SEQUENCE_LENGTH", "12"))
HIDDEN_SIZE = 32
SEED = 42

torch.manual_seed(SEED)
np.random.seed(SEED)
random.seed(SEED)


class Encoder(nn.Module):
    def __init__(self, n_features: int, hidden: int):
        super().__init__()
        self.lstm = nn.LSTM(n_features, hidden, batch_first=True)

    def forward(self, x):
        _, (h_n, _) = self.lstm(x)
        return h_n[-1]  # (batch, hidden)


class Decoder(nn.Module):
    def __init__(self, seq_len: int, hidden: int, n_features: int):
        super().__init__()
        self.seq_len = seq_len
        self.lstm = nn.LSTM(hidden, hidden, batch_first=True)
        self.out = nn.Linear(hidden, n_features)

    def forward(self, z):
        # Повторяем латентный вектор на каждый шаг последовательности
        z = z.unsqueeze(1).repeat(1, self.seq_len, 1)
        y, _ = self.lstm(z)
        return self.out(y)


class LSTMAutoencoder(nn.Module):
    def __init__(self, seq_len: int = SEQ_LEN, n_features: int = 1, hidden: int = HIDDEN_SIZE):
        super().__init__()
        self.encoder = Encoder(n_features, hidden)
        self.decoder = Decoder(seq_len, hidden, n_features)

    def forward(self, x):
        return self.decoder(self.encoder(x))


def _synthetic_normal_batch(n: int, seq_len: int) -> np.ndarray:
    """Генерирует n 'нормальных' серий загрузки CPU: плавный дрейф + шум, 0..1."""
    sequences = np.zeros((n, seq_len), dtype=np.float32)
    for i in range(n):
        base = np.random.uniform(5, 60)
        drift = np.cumsum(np.random.normal(0, 1.2, seq_len))
        noise = np.random.normal(0, 1.0, seq_len)
        seq = np.clip(base + drift + noise, 0, 100) / 100.0
        sequences[i] = seq
    return sequences


class AnomalyDetector:
    """Обёртка: обучение при старте + предсказание anomaly/confidence."""

    def __init__(self, seq_len: int = SEQ_LEN):
        self.seq_len = seq_len
        self.model = LSTMAutoencoder(seq_len=seq_len)
        self.threshold: float = 0.0
        self.ready = False

    def train(self, epochs: int = 40, batch_size: int = 64) -> None:
        data = _synthetic_normal_batch(600, self.seq_len)
        x = torch.from_numpy(data).unsqueeze(-1)  # (N, seq, 1)

        opt = torch.optim.Adam(self.model.parameters(), lr=1e-2)
        loss_fn = nn.MSELoss()

        self.model.train()
        for epoch in range(epochs):
            perm = torch.randperm(x.size(0))
            total = 0.0
            for i in range(0, x.size(0), batch_size):
                batch = x[perm[i:i + batch_size]]
                opt.zero_grad()
                recon = self.model(batch)
                loss = loss_fn(recon, batch)
                loss.backward()
                opt.step()
                total += loss.item() * batch.size(0)
            if (epoch + 1) % 10 == 0:
                print(f"[train] epoch {epoch + 1}/{epochs}, loss={total / x.size(0):.5f}")

        # Калибровка порога на отдельной валидационной выборке нормальных серий
        self.model.eval()
        val = torch.from_numpy(_synthetic_normal_batch(200, self.seq_len)).unsqueeze(-1)
        with torch.no_grad():
            recon = self.model(val)
            errors = ((recon - val) ** 2).mean(dim=(1, 2)).numpy()
        self.threshold = float(errors.mean() + 3 * errors.std())
        self.ready = True
        print(f"[train] готово, порог ошибки реконструкции = {self.threshold:.5f}")

    def predict(self, values: list[float]) -> tuple[bool, float]:
        """Возвращает (anomaly, confidence) для серии значений 0..100."""
        if not self.ready:
            return False, 0.0

        seq = list(values)[-self.seq_len:]
        if len(seq) < self.seq_len:  # дополняем слева первым значением
            pad = [seq[0] if seq else 0.0] * (self.seq_len - len(seq))
            seq = pad + seq

        arr = np.clip(np.array(seq, dtype=np.float32), 0, 100) / 100.0
        x = torch.from_numpy(arr).reshape(1, self.seq_len, 1)

        self.model.eval()
        with torch.no_grad():
            recon = self.model(x)
            err = float(((recon - x) ** 2).mean().item())

        # Сигмоида с центром в пороге: err == threshold -> confidence 0.5
        scale = max(self.threshold / 4, 1e-6)
        confidence = 1.0 / (1.0 + math.exp(-(err - self.threshold) / scale))
        anomaly_threshold = float(os.getenv("ANOMALY_THRESHOLD", "0.65"))
        return confidence >= anomaly_threshold, round(confidence, 4)
