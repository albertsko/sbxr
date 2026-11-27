package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func (d *Daemon) telemetry(ctx context.Context, override string) error {
	var cfg struct {
		Endpoint string `json:"otel_endpoint"`
	}

	data, err := os.ReadFile(filepath.Join(filepath.Dir(d.paths.State), "config.json"))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read daemon config: %w", err)
	}

	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return fmt.Errorf("read telemetry endpoint: %w", err)
		}
	}

	if override != "" {
		cfg.Endpoint = override
	}

	if cfg.Endpoint == "" {
		return nil
	}

	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("expected an HTTP(S) OTLP metrics URL")
	}

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			d.mu.Lock()
			n := len(d.hosts)
			d.mu.Unlock()

			point := map[string]string{"timeUnixNano": strconv.FormatInt(time.Now().UnixNano(), 10), "asInt": strconv.Itoa(n)}
			metric := map[string]any{"name": "sbxr.hosts", "gauge": map[string]any{"dataPoints": []any{point}}}
			resource := map[string]any{"scopeMetrics": []any{map[string]any{"scope": map[string]string{"name": "sbxr"}, "metrics": []any{metric}}}}

			body, err := json.Marshal(map[string]any{"resourceMetrics": []any{resource}})
			if err != nil {
				log.Print("encode OTLP metrics failed")
				continue
			}

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
			if err != nil {
				log.Print("create OTLP request failed")
				continue
			}

			req.Header.Set("Content-Type", "application/json")

			resp, err := client.Do(req)
			if err != nil {
				log.Print("OTLP export failed")
				continue
			}

			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				log.Printf("OTLP collector status %d", resp.StatusCode)
			}
		}
	}()

	return nil
}
