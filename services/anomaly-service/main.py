"""anomaly-service — FastAPI-сервис обнаружения аномалий на LSTM-автоэнкодере.

Эндпоинты:
    POST /predict  {"values": [55.2, 58.1, ...], "metric": "cpu"}
                   -> {"anomaly": true/false, "confidence": 0.0..1.0}
    GET  /health   -> статус сервиса и готовность модели
"""

import os

from fastapi import FastAPI, HTTPException
from pydantic import BaseModel, Field

from model import AnomalyDetector, SEQ_LEN

app = FastAPI(title="Anomaly Detection Service", version="1.0.0")
detector = AnomalyDetector(seq_len=SEQ_LEN)


class PredictRequest(BaseModel):
    values: list[float] = Field(..., min_length=1, description="Серия значений метрики, 0..100")
    metric: str = "cpu"


class PredictResponse(BaseModel):
    anomaly: bool
    confidence: float


@app.on_event("startup")
def train_model() -> None:
    print(f"[startup] обучение LSTM-автоэнкодера (seq_len={SEQ_LEN})...")
    detector.train()


@app.post("/predict", response_model=PredictResponse)
def predict(req: PredictRequest) -> PredictResponse:
    if not detector.ready:
        raise HTTPException(status_code=503, detail="Модель ещё обучается, попробуйте позже")
    anomaly, confidence = detector.predict(req.values)
    return PredictResponse(anomaly=anomaly, confidence=confidence)


@app.get("/health")
def health() -> dict:
    return {
        "status": "ok" if detector.ready else "training",
        "model": "lstm-autoencoder",
        "sequence_length": SEQ_LEN,
        "anomaly_threshold": float(os.getenv("ANOMALY_THRESHOLD", "0.65")),
    }
