// metrics-service — принимает метрики от агентов и сохраняет в PostgreSQL.
// Эндпоинты:
//   POST /metrics            — сохранить метрику
//   GET  /metrics?host=&limit= — последние N метрик хоста (по возрастанию времени)
//   GET  /hosts              — список известных хостов
//   GET  /health             — проверка живости
package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	_ "github.com/lib/pq"
)

type Metric struct {
	ID          int64     `json:"id,omitempty"`
	Host        string    `json:"host"`
	CPUPercent  float64   `json:"cpu_percent"`
	RAMPercent  float64   `json:"ram_percent"`
	DiskPercent float64   `json:"disk_percent"`
	NetRxKbps   float64   `json:"net_rx_kbps"`
	NetTxKbps   float64   `json:"net_tx_kbps"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
}

var db *sql.DB

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func handleMetrics(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var m Metric
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.Host == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "некорректное тело запроса"})
			return
		}
		_, err := db.Exec(`INSERT INTO metrics
			(host, cpu_percent, ram_percent, disk_percent, net_rx_kbps, net_tx_kbps)
			VALUES ($1,$2,$3,$4,$5,$6)`,
			m.Host, m.CPUPercent, m.RAMPercent, m.DiskPercent, m.NetRxKbps, m.NetTxKbps)
		if err != nil {
			log.Printf("ошибка INSERT: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ошибка записи в БД"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]string{"status": "ok"})

	case http.MethodGet:
		host := r.URL.Query().Get("host")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 60
		}
		query := `SELECT id, host, cpu_percent, ram_percent, disk_percent,
		                 net_rx_kbps, net_tx_kbps, created_at
		          FROM metrics`
		args := []any{}
		if host != "" {
			query += ` WHERE host = $1 ORDER BY created_at DESC LIMIT $2`
			args = append(args, host, limit)
		} else {
			query += ` ORDER BY created_at DESC LIMIT $1`
			args = append(args, limit)
		}
		rows, err := db.Query(query, args...)
		if err != nil {
			log.Printf("ошибка SELECT: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ошибка чтения из БД"})
			return
		}
		defer rows.Close()

		out := []Metric{}
		for rows.Next() {
			var m Metric
			if err := rows.Scan(&m.ID, &m.Host, &m.CPUPercent, &m.RAMPercent,
				&m.DiskPercent, &m.NetRxKbps, &m.NetTxKbps, &m.CreatedAt); err == nil {
				out = append(out, m)
			}
		}
		// Разворачиваем: отдаём по возрастанию времени — удобно для графиков
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		writeJSON(w, http.StatusOK, out)

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "метод не поддерживается"})
	}
}

func handleHosts(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`SELECT DISTINCT host FROM metrics ORDER BY host`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ошибка чтения из БД"})
		return
	}
	defer rows.Close()
	hosts := []string{}
	for rows.Next() {
		var h string
		if rows.Scan(&h) == nil {
			hosts = append(hosts, h)
		}
	}
	writeJSON(w, http.StatusOK, hosts)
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
	port := envOr("HTTP_PORT", "8081")

	db = connectDB(dsn)
	defer db.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", handleMetrics)
	mux.HandleFunc("/hosts", handleHosts)
	mux.HandleFunc("/health", handleHealth)

	log.Printf("metrics-service слушает :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
