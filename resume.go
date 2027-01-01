package main

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The report schema is unchanged from 1.5. The execution adapter is not an input.
func sameInputs(old, sig string) bool {
	a, b := strings.SplitN(old, "|", 4), strings.SplitN(sig, "|", 4)
	if len(a) != 4 || len(b) != 4 || a[0] != b[0] || a[1] != b[1] {
		return false
	}
	x, y := strings.Split(strings.TrimSuffix(a[3], ";"), ";"), strings.Split(strings.TrimSuffix(b[3], ";"), ";")
	if len(x) != len(y) {
		return false
	}
	for i, p := range x {
		k, m, ok := strings.Cut(p, "-")
		l, n, yes := strings.Cut(y[i], "-")
		if !ok || !yes || k != l {
			return false
		}
		size, ts, ok := strings.Cut(m, "-")
		sz, stamp, yes := strings.Cut(n, "-")
		if !ok || !yes || size != sz {
			return false
		}
		t1, e := strconv.ParseInt(ts, 10, 64)
		t2, f := strconv.ParseInt(stamp, 10, 64)
		if e != nil || f != nil || time.Unix(0, t1).Sub(time.Unix(0, t2)).Abs() > 2*time.Second {
			return false
		}
	}
	return true
}
func regular(p string) bool {
	st, e := os.Lstat(p)
	return e == nil && st.Mode().IsRegular() && st.Size() > 0
}
func finished(target, sig string) bool {
	stamp := filepath.Join(target, "finished.txt")
	if !safeDir(filepath.Dir(target)) || !safeDir(target) || !regular(stamp) {
		return false
	}
	old, e := os.ReadFile(stamp)
	if e != nil || !sameInputs(string(old), sig) {
		return false
	}
	return outputs(target)
}
func outputs(target string) bool {
	p := filepath.Join(target, "C4-Share.zip")
	if !regular(p) || !regular(filepath.Join(target, "Report.html")) {
		return false
	}
	z, e := zip.OpenReader(p)
	if e != nil {
		return false
	}
	defer z.Close()
	for _, f := range z.File {
		if f.Name == "Report.html" && f.UncompressedSize64 > 0 {
			return true
		}
	}
	return false
}
func markDone(target, sig string) error {
	if !outputs(target) {
		return fmt.Errorf("缺少報告或分享包，未標記完成")
	}
	f, e := os.CreateTemp(target, ".done-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.WriteString(sig)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(target, "finished.txt"))
}

var retryAfter = map[string]time.Time{}
