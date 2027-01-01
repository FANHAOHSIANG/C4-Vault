package main

import (
	"context"

	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPipeline(t *testing.T) {
	if os.Getenv("C4_SAMPLE") == "" {
		t.Skip()
	}
	dir := t.TempDir()
	homeDir = t.TempDir()
	a, e := folder(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = apply(a); e != nil {
		t.Fatal(e)
	}
	a = config()
	engineDir, _ = filepath.Abs("engine")
	envDir = t.TempDir()
	py = os.Getenv("C4_PY")
	os.WriteFile(filepath.Join(envDir, "complete"), []byte("1"), 0600)
	s := "00000001--1111111111--2"
	os.Mkdir(filepath.Join(a.Path, s), 0700)
	b, e := os.ReadFile(os.Getenv("C4_SAMPLE"))
	if e != nil {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(a.Path, s, "rlog.zst"), b, 0600)
	if e = begin("all", nil); e != nil {
		t.Fatal(e)
	}
	for info().Busy {
		time.Sleep(100 * time.Millisecond)
	}
	t.Log(info().Message)
	if info().Count != 1 {
		t.Fatal(info())
	}
	if e = analyzeBatch(context.Background(), nil, true); e != nil || info().Count != 1 {
		t.Fatal("repeat")
	}
	first := checkedTrip(t, a.Path, "00000001--1111111111", 1, 1)
	if first.Closed || first.Missing != 2 || first.Start <= 0 {
		t.Fatal(first)
	}
	target := filepath.Join(a.Path, "C4-Analysis", s)
	stamp := filepath.Join(target, "finished.txt")
	old, _ := os.ReadFile(stamp)
	ana.Lock()
	analysis.Options.Device = 2
	ana.Unlock()
	path := filepath.Join(a.Path, s, "rlog.zst")
	st, _ := os.Stat(path)
	os.Chtimes(path, st.ModTime(), st.ModTime().Add(time.Second))
	second := "00000001--1111111111--3"
	os.Mkdir(filepath.Join(a.Path, second), 0700)
	os.WriteFile(filepath.Join(a.Path, second, "rlog.zst"), b, 0600)
	if e = analyzeBatch(context.Background(), nil, false); e != nil || info().Count != 2 {
		t.Fatal(e, info())
	}
	secondPack := checkedTrip(t, a.Path, "00000001--1111111111", 2, 1)
	if first.Version == secondPack.Version || secondPack.Parts[0].First != 2 || secondPack.Parts[0].Last != 3 {
		t.Fatal(secondPack)
	}
	after, _ := os.ReadFile(stamp)
	if string(after) != string(old) {
		t.Fatal("existing stamp changed")
	}
	if e = analyzeBatch(context.Background(), nil, true); e != nil || info().Count != 2 {
		t.Fatal(e, info())
	}
	t.Log(info().Message)
	os.WriteFile(filepath.Join(target, "C4-Share.zip"), []byte("bad"), 0600)
	if finished(target, string(old)) {
		t.Fatal("corrupt zip")
	}
	ana.Lock()
	analysis.Options.Device = 0
	ana.Unlock()
}
func TestJetlinkGuard(t *testing.T) {
	for _, p := range []string{"/Applications/Jetlink.app/Contents/MacOS/Jetlink", "JetLink", "JetlinkHelper", "/opt/jet-link"} {
		if !hasJet(p) {
			t.Fatal(p)
		}
	}
	if hasJet("C4Vault\nSafari\n/Applications/Mail.app/Contents/MacOS/Mail") {
		t.Fatal("false positive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	e := proc(ctx, "/bin/sh", "-c", "sleep 12 & wait")
	if e == nil || time.Since(t0) > 3*time.Second {
		t.Fatal("process group cancellation")
	}
}
func TestSharing(t *testing.T) {
	a := "1.5|false|0|rlog.zst-111-3000000000;"
	for _, v := range []string{"1.5|true|0|rlog.zst-111-3000000000;", a + "ecamera.hevc-20-40;", strings.Replace(a, "111", "222", 1), strings.Replace(a, "3000", "6000", 1), "broken"} {
		if sameInputs(a, v) {
			t.Fatalf("%s should run", v)
		}
	}
	if !sameInputs(a, "1.5|false|3|rlog.zst-111-2000000000;") {
		t.Fatal("device changed")
	}
}
