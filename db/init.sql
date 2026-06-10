-- Инициализация БД системы мониторинга
-- Выполняется автоматически при первом старте контейнера postgres

CREATE TABLE IF NOT EXISTS metrics (
    id           BIGSERIAL PRIMARY KEY,
    host         TEXT NOT NULL,
    cpu_percent  DOUBLE PRECISION NOT NULL DEFAULT 0,
    ram_percent  DOUBLE PRECISION NOT NULL DEFAULT 0,
    disk_percent DOUBLE PRECISION NOT NULL DEFAULT 0,
    net_rx_kbps  DOUBLE PRECISION NOT NULL DEFAULT 0,
    net_tx_kbps  DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_metrics_host_time
    ON metrics (host, created_at DESC);

CREATE TABLE IF NOT EXISTS alerts (
    id         BIGSERIAL PRIMARY KEY,
    host       TEXT NOT NULL,
    -- 'threshold' — превышение порога, 'ml_anomaly' — аномалия от LSTM
    type       TEXT NOT NULL,
    metric     TEXT NOT NULL,             -- cpu | ram | disk
    value      DOUBLE PRECISION,          -- фактическое значение метрики
    threshold  DOUBLE PRECISION,          -- порог (для type = threshold)
    confidence DOUBLE PRECISION,          -- уверенность модели (для ml_anomaly)
    message    TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_alerts_time ON alerts (created_at DESC);
