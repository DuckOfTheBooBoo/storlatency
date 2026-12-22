package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFIOStreamingAndFinalMeasurements(t *testing.T) {
	const report = `{"jobs":[{"error":0,"read":{"io_bytes":%d,"runtime":%d,"bw_bytes":20000000,"iops":124,"clat_ns":{"mean":500000,"max":12000000,"percentile":{"99.900000":8000000}}},"write":{"io_bytes":%d}}]}`
	payload := fmt.Sprintf(report, 10000000, 1000, 0) + "\n" + fmt.Sprintf(report, 30000000, 2000, 0)
	var points []sample
	final, err := readFIO(strings.NewReader(payload), "sequential", func(point sample) { points = append(points, point) })
	if len(points) != 2 || points[0].MBps != 10 || points[1].MBps != 20 {
		t.Fatalf("unexpected throughput samples: %+v", points)
	}
	metrics, err := fioMeasurement(final, err, 2)
	if err != nil || metrics.MBps != 20 || metrics.P999MS != 8 || metrics.MeanMS != 0.5 {
		t.Fatalf("unexpected metrics: %+v (%v)", metrics, err)
	}
	final, err = readFIO(strings.NewReader(fmt.Sprintf(report, 30000000, 2000, 4096)), "sequential", func(sample) {})
	if _, err = fioMeasurement(final, err, 2); err == nil {
		t.Fatal("accepted a non-read result")
	}
}

func TestSavedRunSSE(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	s := &server{dir: t.TempDir(), changed: make(chan struct{})}
	dir := filepath.Join(s.dir, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{"ID":"`+id+`","State":"Finished"}`), 0600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/runs/"+id+"/events", nil)
	req.SetPathValue("id", id)
	response := httptest.NewRecorder()
	s.events(response, req)
	if response.Code != 200 || !response.Flushed || !strings.Contains(response.Body.String(), `"State":"Finished"`) {
		t.Fatalf("unexpected SSE response: %d %s", response.Code, response.Body.String())
	}
}
