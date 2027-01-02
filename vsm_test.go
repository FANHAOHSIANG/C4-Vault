package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vsmTestSettings(t *testing.T) {
	t.Helper()
	ana.Lock()
	saved := analysis
	analysis = analysisView{}
	ana.Unlock()
	prevEngine, prevEnv, prevPy := engineDir, envDir, py
	t.Cleanup(func() {
		ana.Lock()
		analysis = saved
		ana.Unlock()
		engineDir, envDir, py = prevEngine, prevEnv, prevPy
	})
}
func TestVSMPrivacyAndResume(t *testing.T) {
	vsmTestSettings(t)
	dir := tripFolder(t)
	opts := analysisPrefs{VSM: true}
	if _, err := centerApi("ai-settings", nil, opts); err == nil {
		t.Fatal("no calibration")
	}
	mask := windowsConfig{Width: 960, Height: 480, Space: maskSpace, Confirmed: true,
		Left: [][2]int{{30, 90}, {381, 90}, {381, 345}, {30, 345}}, Right: [][2]int{{590, 90}, {941, 90}, {941, 345}, {590, 345}}}
	if !mask.valid() {
		t.Fatal("mask")
	}
	other := mask
	other.Right = mask.Left
	if other.valid() {
		t.Fatal("same side")
	}
	mustTrip(t, strictDir(tripBase(dir)))
	mustTrip(t, atomicTripJSON(tripBase(dir), maskFile, &mask))
	if _, err := centerApi("ai-settings", nil, analysisPrefs{VSM: true, DM: true}); err == nil {
		t.Fatal("unmasked DM enabled")
	}
	_, err := centerApi("ai-settings", nil, opts)
	mustTrip(t, err)
	seg := "test--0"
	src := filepath.Join(dir, seg)
	mustTrip(t, os.Mkdir(src, 0700))
	mustTrip(t, os.WriteFile(filepath.Join(src, "rlog.zst"), []byte("r"), 0600))
	before := inputSignature(src, opts, profile(dir, true))
	mustTrip(t, os.WriteFile(filepath.Join(src, "dcamera.hevc"), []byte("d"), 0600))
	after := inputSignature(src, opts, profile(dir, true))
	opts.Device = 3
	if sameInputs(before, after) || !sameInputs(after, inputSignature(src, opts, profile(dir, true))) {
		t.Fatal("resume rules")
	}
	sampleSegment(t, dir, seg, 55, true)
	target := filepath.Dir(segmentPath(dir, seg))
	mustTrip(t, atomicTripJSON(target, "TripSegment.json", segmentInfo{End: true, VSM: true, VSMEvents: 8, VSMClips: 3}))
	mustTrip(t, markDone(target, after))
	tripPass(t, dir, true, 1)
	m := checkedTrip(t, dir, "test", 1, 1)
	accessible := func() bool { _, ok := tripDownload(dir, m.Route, m.Version, m.Parts[0].Name, false); return ok }
	if !m.VSM || m.VSMProfile == "" || !readableReport(target) || !accessible() {
		t.Fatal("expected access")
	}
	_, err = centerApi("ai-settings", nil, analysisPrefs{})
	mustTrip(t, err)
	if readableReport(target) || accessible() {
		t.Fatal("stale VSM access after disabling")
	}
	_, err = centerApi("ai-settings", nil, opts)
	mustTrip(t, err)
	mask.Left[0][0]++
	mustTrip(t, atomicTripJSON(tripBase(dir), maskFile, &mask))
	if readableReport(target) || accessible() || sameInputs(after, inputSignature(src, opts, profile(dir, true))) {
		t.Fatal("previous mask exposed")
	}
	mustTrip(t, markDone(target, "1.5|true|0|rlog.zst-1-1;"))
	if readableReport(target) {
		t.Fatal("old unmasked DM exposed")
	}
	for _, s := range []string{"dcamera.hevc", "../vsm-01-0.0s.mp4", "Replay.mp4", "VSM-windows.json", "vsm-01.mp4"} {
		if movie.MatchString(s) || reportAsset.MatchString(s) {
			t.Fatal(s)
		}
	}
}
func TestVSMEndToEnd(t *testing.T) {
	fixture := os.Getenv("C4_VSM_FIXTURE")
	if fixture == "" || os.Getenv("C4_PY") == "" {
		t.Skip("requires synthetic fixture and installed engine")
	}
	vsmTestSettings(t)
	dir := tripFolder(t)
	engineDir, _ = filepath.Abs("engine")
	envDir = t.TempDir()
	py = os.Getenv("C4_PY")
	mustTrip(t, os.WriteFile(filepath.Join(envDir, "complete"), []byte("1"), 0600))
	seg := "test--0"
	mustTrip(t, os.Mkdir(filepath.Join(dir, seg), 0700))
	for _, file := range []string{"rlog.zst", "dcamera.hevc"} {
		b, e := os.ReadFile(filepath.Join(fixture, seg, file))
		mustTrip(t, e)
		mustTrip(t, os.WriteFile(filepath.Join(dir, seg, file), b, 0600))
	}
	var mask windowsConfig
	if !tinyJSON(filepath.Join(tripBase(fixture), maskFile), &mask) {
		t.Fatal("fixture")
	}
	out, err := centerApi("ai-vsm-frame", []Item{{S: seg}}, analysisPrefs{})
	mustTrip(t, err)
	b, err := json.Marshal(out)
	mustTrip(t, err)
	var preview struct {
		Frame struct {
			Width, Height int
			JPEG          string
		}
		Segment, Mount string
	}
	mustTrip(t, json.Unmarshal(b, &preview))
	if preview.Frame.Width != mask.Width || preview.Frame.Height != mask.Height || len(preview.Frame.JPEG) < 128 || preview.Segment != seg || preview.Mount == "" {
		t.Fatal("preview")
	}
	opts := analysisPrefs{Windows: &mask, Device: -1, VSM: true}
	if _, e := centerApi("ai-vsm-save", nil, opts); e == nil {
		t.Fatal("changed drive")
	}
	opts.Mount = preview.Mount
	_, err = centerApi("ai-vsm-save", nil, opts)
	mustTrip(t, err)
	_, err = centerApi("ai-settings", nil, opts)
	mustTrip(t, err)
	mustTrip(t, analyzeBatch(context.Background(), nil, false))
	m := checkedTrip(t, dir, "test", 1, 1)
	if !m.Closed || m.DM || !m.VSM || m.VSMClips < 1 || m.VSMEvents < 1 || m.Parts[0].Bytes > tripLimit {
		t.Fatal(m)
	}
	file, ok := tripDownload(dir, m.Route, m.Version, m.Parts[0].Name, false)
	if !ok {
		t.Fatal("trip")
	}
	z, e := zip.OpenReader(file)
	mustTrip(t, e)
	defer z.Close()
	csv, mp4 := 0, 0
	for _, f := range z.File {
		if strings.Contains(f.Name, "dcamera") || strings.Contains(f.Name, "VSM-windows") || strings.HasSuffix(f.Name, ".hevc") {
			t.Fatal(f.Name)
		}
		if strings.HasPrefix(f.Name, seg+"/vsm-") {
			if strings.HasSuffix(f.Name, ".csv") {
				csv++
			}
			if movie.MatchString(filepath.Base(f.Name)) && f.UncompressedSize64 > 1000 {
				mp4++
			}
		}
	}
	if csv != 3 || mp4 != m.VSMClips {
		t.Fatal(csv, mp4, m)
	}
	t.Log("events, clips, bytes", m.VSMEvents, m.VSMClips, m.Parts[0].Bytes)
	opts.Device = 2
	_, e = centerApi("ai-settings", nil, opts)
	mustTrip(t, e)
	mustTrip(t, analyzeBatch(context.Background(), nil, false))
	if info().Count != 1 || checkedTrip(t, dir, "test", 1, 1).Version != m.Version {
		t.Fatal("reran unchanged segment")
	}
}
