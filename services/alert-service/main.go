// alert-service — фоновым циклом проверяет последние метрики каждого хоста:
//  1) пороговые алерты (CPU/RAM/диск выше заданных значений),
//  2) ML-алерты: отправляет последнюю серию CPU в anomaly-service (LSTM)
//     и создаёт алерт, если модель видит аномалию.
// Эндпоинты:
//   GET /alerts?limit= — последние алерты
//   GET /health
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	_ "github.com/lib/pq"
)

type Alert struct {
	ID         int64     `json:"id"`
	Host       string    `json:"host"`
	Type       string    `json:"type"` // threshold | ml_anomaly
	Metric     string    `json:"metric"`
	Value      float64   `json:"value"`
	Threshold  float64   `json:"threshold"`
	Confidence float64   `json:"confidence"`
	Message    string    `json:"message"`
	CreatedAt  time.Time `json:"created_at"`
}

type anomalyResponse struct {
	Anomaly    bool    `json:"anomaly"`
	Confidence float64 `json:"confidence"`
}

var (
	db         *sql.DB
	anomalyURL string
	httpClient = &http.Client{Timeout: 5 * time.Second}

	cpuThreshold  float64
	ramThreshold  float64
	diskThreshold float64
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil {
		return v
	}
	return def
}

func connectDB(dsn string) *sql.DB {
	var d *sql.DB
	var err error
	for i := 0; i < 30; i++ {
		d, err = sql.Open("postgres", dsn)
		if err == nil {
			if err = d.Ping(); err == nil {
				return d
			}
		}
		log.Printf("ожидание PostgreSQL (%d/30): %v", i+1, err)
		time.Sleep(2 * time.Second)
	}
	log.Fatalf("не удалось подключиться к БД: %v", err)
	return nil
}

// recentAlertExists — защита от дублей: тот же алерт не чаще раза в 2 минуты.
func recentAlertExists(host, alertType, metric string) bool {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM alerts
		WHERE host=$1 AND type=$2 AND metric=$3
		  AND created_at > now() - interval '2 minutes'`,
		host, alertType, metric).Scan(&n)
	return err == nil && n > 0
}

func insertAlert(a Alert) {
	_, err := db.Exec(`INSERT INTO alerts
		(host, type, metric, value, threshold, confidence, message)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		a.Host, a.Type, a.Metric, a.Value, a.Threshold, a.Confidence, a.Message)
	if err != nil {
		log.Printf("ошибка записи алерта: %v", err)
		return
	}
	log.Printf("АЛЕРТ [%s] %s", a.Type, a.Message)
}

func checkThresholds(host string) {
	var cpu, ram, disk float64
	err := db.QueryRow(`SELECT cpu_percent, ram_percent, disk_percent
		FROM metrics WHERE host=$1 ORDER BY created_at DESC LIMIT 1`, host).
		Scan(&cpu, &ram, &disk)
	if err != nil {
		return
	}

	checks := []struct {
		metric    string
		value     float64
		threshold float64
		label     string
	}{
		{"cpu", cpu, cpuThreshold, "CPU"},
		{"ram", ram, ramThreshold, "RAM"},
		{"disk", disk, diskThreshold, "Диск"},
	}
	for _, c := range checks {
		if c.value >= c.threshold && !recentAlertExists(host, "threshold", c.metric) {
			insertAlert(Alert{
				Host: host, Type: "threshold", Metric: c.metric,
				Value: c.value, Threshold: c.threshold,
				Message: fmt.Sprintf("%s: %s %.1f%% превысил порог %.0f%%",
					host, c.label, c.value, c.threshold),
			})
		}
	}
}

func checkAnomaly(host string, seqLen int) {
	rows, err := db.Query(`SELECT cpu_percent FROM
		(SELECT cpu_percent, created_at FROM metrics
		 WHERE host=$1 ORDER BY created_at DESC LIMIT $2) s
		ORDER BY created_at ASC`, host, seqLen)
	if err != nil {
		return
	}
	defer rows.Close()

	values := []float64{}
	for rows.Next() {
		var v float64
		if rows.Scan(&v) == nil {
			values = append(values, v)
		}
	}
	if len(values) < seqLen {
		return // ещё мало данных для модели
	}

	body, _ := json.Marshal(map[string]any{"values": values, "metric": "cpu"})
	resp, err := httpClient.Post(anomalyURL+"/predict", "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("anomaly-service недоступен: %v", err)
		return
	}
	defer resp.Body.Close()

	var ar anomalyResponse
	if json.NewDecoder(resp.Body).Decode(&ar) != nil {
		return
	}
	if ar.Anomaly && !recentAlertExists(host, "ml_anomaly", "cpu") {
		last := values[len(values)-1]
		insertAlert(Alert{
			Host: host, Type: "ml_anomaly", Metric: "cpu",
			Value: last, Confidence: ar.Confidence,
			Message: fmt.Sprintf("%s: LSTM обнаружила аномалию в поведении CPU (уверенность %.0f%%)",
				host, ar.Confidence*100),
		})
	}
}

func watchLoop(interval time.Duration, seqLen int) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		rows, err := db.Query(`SELECT DISTINCT host FROM metrics`)
		if err != nil {
			continue
		}
		hosts := []string{}
		for rows.Next() {
			var h string
			if rows.Scan(&h) == nil {
				hosts = append(hosts, h)
			}
		}
		rows.Close()

		for _, h := range hosts {
			checkThresholds(h)
			checkAnomaly(h, seqLen)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func handleAlerts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := db.Query(`SELECT id, host, type, metric,
		COALESCE(value,0), COALESCE(threshold,0), COALESCE(confidence,0),
		message, created_at
		FROM alerts ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ошибка чтения из БД"})
		return
	}
	defer rows.Close()

	out := []Alert{}
	for rows.Next() {
		var a Alert
		if rows.Scan(&a.ID, &a.Host, &a.Type, &a.Metric, &a.Value,
			&a.Threshold, &a.Confidence, &a.Message, &a.CreatedAt) == nil {
			out = append(out, a)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := db.Ping(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "db down"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func main() {
	dsn := envOr("DATABASE_URL", "postgres://monitoring:monitoring_pass@localhost:5432/monitoring?sslmode=disable")
	port := envOr("HTTP_PORT", "8082")
	anomalyURL = envOr("ANOMALY_SERVICE_URL", "http://localhost:8000")

	cpuThreshold = envFloat("CPU_THRESHOLD", 85)
	ramThreshold = envFloat("RAM_THRESHOLD", 90)
	diskThreshold = envFloat("DISK_THRESHOLD", 90)
	intervalSec, _ := strconv.Atoi(envOr("CHECK_INTERVAL_SEC", "10"))
	if intervalSec <= 0 {
		intervalSec = 10
	}
	seqLen, _ := strconv.Atoi(envOr("SEQUENCE_LENGTH", "12"))
	if seqLen <= 0 {
		seqLen = 12
	}

	db = connectDB(dsn)
	defer db.Close()

	go watchLoop(time.Duration(intervalSec)*time.Second, seqLen)

	mux := http.NewServeMux()
	mux.HandleFunc("/alerts", handleAlerts)
	mux.HandleFunc("/health", handleHealth)

	log.Printf("alert-service слушает :%s (пороги: cpu=%.0f ram=%.0f disk=%.0f)",
		port, cpuThreshold, ramThreshold, diskThreshold)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
