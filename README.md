# Пульт — система мониторинга серверов

Микросервисная система мониторинга: Go-агент собирает метрики хоста (CPU, RAM,
диск, сеть) каждые 5 секунд, метрики хранятся в PostgreSQL, alert-service
генерирует пороговые алерты, а Python-сервис с LSTM-автоэнкодером находит
аномалии в поведении нагрузки. Дашборд на Chart.js показывает всё в реальном
времени.

## Архитектура

```
агент ──► metrics-service ──► PostgreSQL
                                  ▲
                                  │
              alert-service ──────┘
                   │
                   ▼
            anomaly-service (FastAPI + LSTM)

фронтенд (nginx) ──► api-gateway ──► metrics / alerts / anomaly
```

| Сервис          | Язык       | Порт | Назначение                                  |
|-----------------|------------|------|---------------------------------------------|
| agent           | Go         | —    | Сбор метрик каждые 5 сек, отправка по HTTP   |
| metrics-service | Go         | 8081 | Приём метрик, хранение в PostgreSQL          |
| alert-service   | Go         | 8082 | Пороговые алерты + опрос ML-сервиса          |
| anomaly-service | Python     | 8000 | FastAPI + LSTM-автоэнкодер, `/predict`       |
| api-gateway     | Go         | 8080 | Единый REST API с CORS для фронтенда         |
| frontend        | HTML/JS    | 3000 | Дашборд: графики Chart.js + раздел ML-алертов|
| postgres        | PostgreSQL | 5432 | База метрик и алертов                        |

## Структура проекта

```
monitoring/
├── docker-compose.yml
├── README.md
├── db/
│   └── init.sql                  # схема БД (создаётся автоматически)
├── services/
│   ├── agent/
│   │   ├── Dockerfile
│   │   ├── go.mod
│   │   └── main.go               # сбор метрик из /proc
│   ├── metrics-service/
│   │   ├── Dockerfile
│   │   ├── go.mod
│   │   ├── go.sum
│   │   └── main.go
│   ├── alert-service/
│   │   ├── Dockerfile
│   │   ├── go.mod
│   │   ├── go.sum
│   │   └── main.go
│   ├── api-gateway/
│   │   ├── Dockerfile
│   │   ├── go.mod
│   │   └── main.go
│   └── anomaly-service/
│       ├── Dockerfile
│       ├── requirements.txt
│       ├── main.py               # FastAPI
│       └── model.py              # LSTM-автоэнкодер (PyTorch)
└── frontend/
    ├── index.html
    ├── style.css
    └── app.js
```

## Запуск

Нужен только установленный Docker (Docker Desktop на Windows/macOS).

```bash
cd monitoring
docker compose up --build
```

Первая сборка занимает несколько минут (скачивается PyTorch). Дальше:

- **Дашборд:** http://localhost:3000
- API gateway: http://localhost:8080/health
- Метрики напрямую: http://localhost:8081/metrics?limit=5
- Алерты: http://localhost:8082/alerts
- ML-сервис: http://localhost:8000/health

Через ~1 минуту после старта на графиках появятся первые точки, а LSTM
накопит достаточно данных (12 точек), чтобы начать оценивать аномалии.

Остановить: `Ctrl+C`, либо `docker compose down`.
Полностью очистить вместе с данными БД: `docker compose down -v`.

## Проверка ML-сервиса вручную

```bash
curl -X POST http://localhost:8000/predict \
  -H "Content-Type: application/json" \
  -d '{"values": [35,36,34,37,35,36,35,95,98,97,99,96]}'
# → {"anomaly": true, "confidence": 1.0}
```

## Настройка

Все пороги и интервалы — в `docker-compose.yml`:

| Переменная           | Сервис          | По умолчанию | Что делает                          |
|----------------------|-----------------|--------------|--------------------------------------|
| `COLLECT_INTERVAL_SEC` | agent         | 5            | Интервал сбора метрик, сек           |
| `CPU_THRESHOLD`      | alert-service   | 85           | Порог алерта по CPU, %               |
| `RAM_THRESHOLD`      | alert-service   | 90           | Порог алерта по RAM, %               |
| `DISK_THRESHOLD`     | alert-service   | 90           | Порог алерта по диску, %             |
| `CHECK_INTERVAL_SEC` | alert-service   | 10           | Как часто проверять алерты, сек      |
| `SEQUENCE_LENGTH`    | anomaly-service | 12           | Длина серии для LSTM                 |
| `ANOMALY_THRESHOLD`  | anomaly-service | 0.65         | Порог уверенности для ML-алерта      |

Чтобы понизить порог CPU до 50% и быстро увидеть алерты, поменяй
`CPU_THRESHOLD: "50"` и перезапусти: `docker compose up -d alert-service`.

## Как это устроено внутри

- **agent** читает `/proc/stat`, `/proc/meminfo`, `/proc/net/dev` и
  `statfs("/")` — без внешних зависимостей. В контейнере он видит метрики
  хост-машины по CPU/RAM (так устроен `/proc` в Docker).
- **anomaly-service** при старте за ~5 секунд обучает LSTM-автоэнкодер на
  синтетических «нормальных» сериях нагрузки, калибрует порог ошибки
  реконструкции (mean + 3σ) и дальше отвечает на `POST /predict` ответом
  `{"anomaly": bool, "confidence": float}`. Резкие скачки и пилообразные
  осцилляции CPU модель видит с уверенностью ~1.0.
- **alert-service** раз в 10 секунд сравнивает последние метрики с порогами и
  шлёт последние 12 точек CPU в ML-сервис. Дубли алертов подавляются:
  одинаковый алерт — не чаще раза в 2 минуты.

## Мониторинг реального хоста (Linux)

По умолчанию агент работает внутри контейнера. На Linux-сервере можно
раскомментировать в `docker-compose.yml` у сервиса `agent` строки `pid: host`
и volume `/:/hostfs:ro` — тогда метрики диска будут от реальной файловой
системы хоста.
