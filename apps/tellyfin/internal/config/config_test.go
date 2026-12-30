package config

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func lookup(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := load(lookup(map[string]string{"API_ID": "123", "API_HASH": "abc"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Telegram.APIID != 123 || cfg.DataDir != "./data" || cfg.HTTP.Addr != ":8080" ||
		cfg.Log.Level != slog.LevelInfo || cfg.Log.Format != LogText {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := load(lookup(map[string]string{
		"API_ID": " 7 ", "API_HASH": "h", "DATA_DIR": "/data", "HTTP_ADDR": ":9000",
		"LOG_LEVEL": "debug", "LOG_FORMAT": "JSON",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Telegram.APIID != 7 || cfg.DataDir != "/data" || cfg.HTTP.Addr != ":9000" ||
		cfg.Log.Level != slog.LevelDebug || cfg.Log.Format != LogJSON {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
}

func TestLoadReportsEveryError(t *testing.T) {
	_, err := load(lookup(map[string]string{"API_ID": "x", "LOG_LEVEL": "loud", "LOG_FORMAT": "xml"}))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"API_ID", "API_HASH", "LOG_LEVEL", "LOG_FORMAT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestLogValueMasksSecrets(t *testing.T) {
	cfg := Config{Telegram: Telegram{APIHash: "hash-secret"}}
	out := fmt.Sprint(cfg.LogValue())
	if strings.Contains(out, "secret") {
		t.Fatalf("secret leaked: %s", out)
	}
}
