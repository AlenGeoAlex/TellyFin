package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
)

func TestLevelCanChangeAtRuntime(t *testing.T) {
	var buf bytes.Buffer
	log, level := New(&buf, config.Log{Level: slog.LevelInfo, Format: config.LogText})

	log.Debug("hidden")
	level.Set(slog.LevelDebug)
	log.Debug("shown")

	if out := buf.String(); strings.Contains(out, "hidden") || !strings.Contains(out, "shown") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestJSONFormat(t *testing.T) {
	var buf bytes.Buffer
	log, _ := New(&buf, config.Log{Level: slog.LevelInfo, Format: config.LogJSON})
	log.Info("hello", "component", "test")

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("not JSON: %q", buf.String())
	}
	if line["msg"] != "hello" || line["component"] != "test" {
		t.Fatalf("unexpected line: %v", line)
	}
}
