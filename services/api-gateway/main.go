// api-gateway — единая точка входа для фронтенда.
// Маршруты:
//   /api/metrics, /api/hosts  → metrics-service
//   /api/alerts               → alert-service
//   /api/predict              → anomaly-service
//   /health                   → агрегированный статус всех сервисов
// Добавляет CORS-заголовки, чтобы дашборд мог ходить в API из браузера.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// makeProxy создаёт reverse proxy на target, срезая префикс /api.
func makeProxy(target string) http.Handler {
	u, err := url.Parse(target)
	if err != nil {
		log.Fatalf("некорректный URL сервиса %q: %v", target, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": "сервис недоступен: " + err.Error()})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api")
		proxy.ServeHTTP(w, r)
	})
}

// cors оборачивает обработчик CORS-заголовками.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkHealth опрашивает /health одного сервиса.
func checkHealth(client *http.Client, baseURL string) string {
	resp, err := client.Get(baseURL + "/health")
	if err != nil {
		return "down"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return "ok"
	}
	return "degraded"
}

func main() {
	port := envOr("HTTP_PORT", "8080")
	metricsURL := envOr("METRICS_SERVICE_URL", "http://localhost:8081")
	alertURL := envOr("ALERT_SERVICE_URL", "http://localhost:8082")
	anomalyURL := envOr("ANOMALY_SERVICE_URL", "http://localhost:8000")

	healthClient := &http.Client{Timeout: 2 * time.Second}

	mux := http.NewServeMux()
	mux.Handle("/api/metrics", makeProxy(metricsURL))
	mux.Handle("/api/hosts", makeProxy(metricsURL))
	mux.Handle("/api/alerts", makeProxy(alertURL))
	mux.Handle("/api/predict", makeProxy(anomalyURL))

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		status := map[string]string{
			"gateway": "ok",
			"metrics": checkHealth(healthClient, metricsURL),
			"alerts":  checkHealth(healthClient, alertURL),
			"anomaly": checkHealth(healthClient, anomalyURL),
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(status)
	})

	log.Printf("api-gateway слушает :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, cors(mux)))
}
