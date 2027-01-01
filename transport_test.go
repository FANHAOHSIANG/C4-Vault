package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestTransfer(t *testing.T) {
	var ready atomic.Bool
	var allow atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/forced_offroad":
			fmt.Fprint(w, `{"ok":true,"reason":"moving"}`)
		case "/vault/transport":
			if r.Method == "POST" && (!allow.Load() || r.Header.Get("X-C4-Vault-Mode") != "transfer") {
				w.WriteHeader(409)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"current":"transfer","pending":"transfer","network":true,"ready":%t}`, ready.Load())
		default:
			mock(w, r)
		}
	}))
	defer srv.Close()
	old := base
	defer func() { base = old }()
	base = srv.URL + "/"
	ctx := context.Background()
	if _, e := link(ctx, "transfer"); e == nil {
		t.Fatal("moving")
	}
	allow.Store(true)
	if _, e := link(ctx, "transfer"); e != nil {
		t.Fatal(e)
	}
	if _, e := mode(ctx, true); e == nil {
		t.Fatal("unhealthy accepted")
	}
	ready.Store(true)
	if drive, e := mode(ctx, true); !drive || e != nil {
		t.Fatal(e)
	}
	if !pin("a") || reserve("a") || !reserve("b") || pin("b") {
		t.Fatal("pin collision")
	}
	reserve("")
	pin("")
	homeDir = t.TempDir()
	a, _ := folder(t.TempDir())
	a.Auto = true
	a.Drive = true
	a.Kinds = []string{"rlog"}
	if e := apply(a); e != nil {
		t.Fatal(e)
	}
	if os.Getenv("C4_SAMPLE") == "" {
		return
	}
	engineDir, _ = filepath.Abs("engine")
	py = os.Getenv("C4_PY")
	ana.Lock()
	analysis.Options.RoadReview = true
	ana.Unlock()
	defer func() { ana.Lock(); analysis.Options.RoadReview = false; ana.Unlock() }()
	d := filepath.Join(a.Path, "z--1")
	os.Mkdir(d, 0700)
	b, _ := os.ReadFile(os.Getenv("C4_SAMPLE"))
	os.WriteFile(filepath.Join(d, "rlog.zst"), b, 0600)
	job.RLock()
	done := make(chan error, 1)
	go func() { done <- analyzeBatch(ctx, nil, true) }()
	limit := time.Now().Add(3 * time.Second)
	for {
		segments.Lock()
		on := segments.reading == "z--1"
		segments.Unlock()
		if on {
			break
		}
		if time.Now().After(limit) {
			job.RUnlock()
			t.Fatal("no concurrent analyzer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	err := automatic(ctx)
	job.RUnlock()
	if e := <-done; e != nil || err != nil || usage() != 2097152 || !regular(filepath.Join(a.Path, "C4-Analysis", "z--1", "finished.txt")) {
		t.Fatal(e, err, usage())
	}
}
