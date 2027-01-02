package main

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows runs the same HEVC fixture and engine as the Mac. Exercise the
// Windows app's directory selection, preview and exact resume signature.
func TestVSMWindows(t *testing.T) {
	fixture := os.Getenv("C4_VSM_FIXTURE")
	if fixture == "" || os.Getenv("C4_PY") == "" {
		t.Skip("requires the synthetic VSM fixture")
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	homeDir = t.TempDir()
	envDir = t.TempDir()
	py = os.Getenv("C4_PY")
	engineDir, _ = filepath.Abs("../engine")
	source = Settings{Path: dir}
	check(os.WriteFile(filepath.Join(envDir, "complete"), []byte("1"), 0600))
	name := "test--0"
	check(os.Mkdir(filepath.Join(dir, name), 0700))
	for _, f := range []string{"rlog.zst", "dcamera.hevc"} {
		b, e := os.ReadFile(filepath.Join(fixture, name, f))
		check(e)
		check(os.WriteFile(filepath.Join(dir, name, f), b, 0600))
	}
	var windows windowsConfig
	if !tinyJSON(filepath.Join(tripBase(fixture), maskFile), &windows) {
		t.Fatal("mask")
	}
	result, e := centerApi("ai-vsm-frame", nil, analysisPrefs{})
	check(e)
	opts := analysisPrefs{VSM: true, Device: -1, Windows: &windows, Mount: result.(map[string]any)["Mount"].(string)}
	_, e = centerApi("ai-vsm-save", nil, opts)
	check(e)
	_, e = centerApi("ai-settings", nil, opts)
	check(e)
	check(analyzeBatch(context.Background(), nil, false))
	m, ok := published(dir, "test")
	if !ok || !m.Closed || m.DM || !m.VSM || m.VSMClips < 1 || len(m.Parts) != 1 || m.Parts[0].Bytes > tripLimit {
		t.Fatal(m)
	}
	path, ok := tripDownload(dir, "test", m.Version, m.Parts[0].Name, false)
	if !ok {
		t.Fatal("package not found")
	}
	z, e := zip.OpenReader(path)
	check(e)
	clips := 0
	for _, f := range z.File {
		if strings.Contains(f.Name, "dcamera") || strings.HasSuffix(f.Name, "Replay.mp4") {
			t.Fatal(f.Name)
		}
		if strings.HasPrefix(f.Name, name+"/vsm-") && strings.HasSuffix(f.Name, ".mp4") && f.UncompressedSize64 > 1000 {
			clips++
		}
	}
	check(z.Close())
	if clips != m.VSMClips {
		t.Fatal("missing clips")
	}
	opts.Device = 0
	_, e = centerApi("ai-settings", nil, opts)
	check(e)
	check(analyzeBatch(context.Background(), nil, false))
	if info().Count != 1 {
		t.Fatal("duplicate analysis")
	}
}
