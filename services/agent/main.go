// agent — собирает метрики хоста (CPU, RAM, диск, сеть) каждые N секунд
// и отправляет их в metrics-service по HTTP.
// Использует только стандартную библиотеку: читает /proc и syscall.Statfs.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Metric struct {
	Host        string  `json:"host"`
	CPUPercent  float64 `json:"cpu_percent"`
	RAMPercent  float64 `json:"ram_percent"`
	DiskPercent float64 `json:"disk_percent"`
	NetRxKbps   float64 `json:"net_rx_kbps"`
	NetTxKbps   float64 `json:"net_tx_kbps"`
}

// readCPUSample возвращает (idle, total) тики из первой строки /proc/stat.
func readCPUSample() (idle, total uint64, err error) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "cpu ") {
			fields := strings.Fields(line)[1:]
			for i, f := range fields {
				v, perr := strconv.ParseUint(f, 10, 64)
				if perr != nil {
					continue
				}
				total += v
				if i == 3 || i == 4 { // idle + iowait
					idle += v
				}
			}
			return idle, total, nil
		}
	}
	return 0, 0, fmt.Errorf("строка cpu не найдена в /proc/stat")
}

// readRAMPercent читает /proc/meminfo и считает занятую память в %.
func readRAMPercent() (float64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	var totalKB, availKB float64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, _ := strconv.ParseFloat(fields[1], 64)
		switch fields[0] {
		case "MemTotal:":
			totalKB = v
		case "MemAvailable:":
			availKB = v
		}
	}
	if totalKB == 0 {
		return 0, fmt.Errorf("MemTotal не найден")
	}
	return (totalKB - availKB) / totalKB * 100, nil
}

// readDiskPercent — заполненность файловой системы корня.
func readDiskPercent() (float64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, err
	}
	total := float64(st.Blocks) * float64(st.Bsize)
	free := float64(st.Bavail) * float64(st.Bsize)
	if total == 0 {
		return 0, fmt.Errorf("нулевой размер ФС")
	}
	return (total - free) / total * 100, nil
}

// readNetBytes — суммарные принятые/отправленные байты по всем интерфейсам кроме lo.
func readNetBytes() (rx, tx uint64, err error) {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0, err
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines[2:] { // первые две строки — заголовок
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		iface := strings.TrimSpace(parts[0])
		if iface == "lo" {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(fields[0], 10, 64)
		t, _ := strconv.ParseUint(fields[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	metricsURL := envOr("METRICS_SERVICE_URL", "http://localhost:8081")
	intervalSec, _ := strconv.Atoi(envOr("COLLECT_INTERVAL_SEC", "5"))
	if intervalSec <= 0 {
		intervalSec = 5
	}
	interval := time.Duration(intervalSec) * time.Second

	host := os.Getenv("HOSTNAME_OVERRIDE")
	if host == "" {
		host, _ = os.Hostname()
	}

	client := &http.Client{Timeout: 4 * time.Second}
	log.Printf("agent: хост=%s, интервал=%s, отправка в %s", host, interval, metricsURL)

	prevIdle, prevTotal, _ := readCPUSample()
	prevRx, prevTx, _ := readNetBytes()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for range ticker.C {
		idle, total, err := readCPUSample()
		if err != nil {
			log.Printf("ошибка чтения CPU: %v", err)
			continue
		}
		cpu := 0.0
		if dTotal := float64(total - prevTotal); dTotal > 0 {
			cpu = (1 - float64(idle-prevIdle)/dTotal) * 100
		}
		prevIdle, prevTotal = idle, total

		ram, err := readRAMPercent()
		if err != nil {
			log.Printf("ошибка чтения RAM: %v", err)
		}
		disk, err := readDiskPercent()
		if err != nil {
			log.Printf("ошибка чтения диска: %v", err)
		}

		rx, tx, err := readNetBytes()
		rxKbps, txKbps := 0.0, 0.0
		if err == nil {
			secs := interval.Seconds()
			rxKbps = float64(rx-prevRx) / secs / 1024 * 8 // килобиты/с
			txKbps = float64(tx-prevTx) / secs / 1024 * 8
			prevRx, prevTx = rx, tx
		}

		m := Metric{
			Host:        host,
			CPUPercent:  round2(cpu),
			RAMPercent:  round2(ram),
			DiskPercent: round2(disk),
			NetRxKbps:   round2(rxKbps),
			NetTxKbps:   round2(txKbps),
		}

		body, _ := json.Marshal(m)
		resp, err := client.Post(metricsURL+"/metrics", "application/json", bytes.NewReader(body))
		if err != nil {
			log.Printf("не удалось отправить метрику: %v", err)
			continue
		}
		resp.Body.Close()
		log.Printf("отправлено: cpu=%.1f%% ram=%.1f%% disk=%.1f%% rx=%.0f kbps tx=%.0f kbps",
			m.CPUPercent, m.RAMPercent, m.DiskPercent, m.NetRxKbps, m.NetTxKbps)
	}
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
