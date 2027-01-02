package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type windowsConfig struct {
	Width     int        `json:"width"`
	Height    int        `json:"height"`
	Space     string     `json:"coordinate_space"`
	Left      [][2]int   `json:"left"`
	Right     [][2]int   `json:"right"`
	Exclude   [][][2]int `json:"exclude,omitempty"`
	Confirmed bool       `json:"confirmed"`
}

const maskFile = "VSM-windows.json"
const maskSpace = "physical_sides_raw_dm_v1"

func (v windowsConfig) valid() bool {
	w, h := v.Width, v.Height
	if v.Space != maskSpace || !v.Confirmed || w < 128 || h < 128 || w > 4096 || h > 4096 || w%2 != 0 || h%2 != 0 || len(v.Exclude) > 8 {
		return false
	}
	var left, right bool
	for n, pts := range append([][][2]int{v.Left, v.Right}, v.Exclude...) {
		if len(pts) < 3 || len(pts) > 64 {
			return false
		}
		minX, maxX, area := w, 0, 0
		for i, q := range pts {
			x, y := q[0], q[1]
			if x < 0 || x >= w || y < 0 || y >= h {
				return false
			}
			minX = min(minX, x)
			maxX = max(maxX, x)
			r := pts[(i+1)%len(pts)]
			area += x*r[1] - y*r[0]
		}
		if n < 2 {
			if math.Abs(float64(area)) < .006*float64(w*h) || float64(maxX-minX+1) > .55*float64(w) {
				return false
			}
			left = left || (minX+maxX+1)*5 <= 4*w
			right = right || (minX+maxX+1)*5 >= 6*w
		} else if area == 0 {
			return false
		}
	}
	return left && right
}
func readMask(dir string) (*windowsConfig, string) {
	root := tripBase(dir)
	p := filepath.Join(root, maskFile)
	if !safeDir(root) {
		return nil, ""
	}
	st, e := os.Lstat(p)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 32768 {
		return nil, ""
	}
	b, e := os.ReadFile(p)
	var v windowsConfig
	if e != nil || json.Unmarshal(b, &v) != nil || !v.valid() {
		return nil, ""
	}
	return &v, fmt.Sprintf("%x", sha256.Sum256(b))
}
func maskKey(dir string) string {
	p := filepath.Join(dir, ".c4vault-id")
	var b []byte
	if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() < 4096 {
		b, _ = os.ReadFile(p)
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte(dir+"\x00"), b...)))
}
func vsmPrefs() bool { ana.Lock(); defer ana.Unlock(); return analysis.Options.VSM }
func profile(dir string, enabled bool) string {
	if !enabled {
		return "1.5"
	}
	_, h := readMask(dir)
	if h == "" {
		return ""
	}
	return "1.11-vsm:" + h
}
func inputSignature(d string, a analysisPrefs, ver string) string {
	src := sources(d, a.DM || a.VSM)
	if src == "" || ver == "" {
		return ""
	}
	return fmt.Sprintf("%s|%t|%d|%s", ver, a.DM, a.Device, src)
}

// The preview is only available over the application's authenticated loopback API.
func windowAPI(op string, items []Item, opts analysisPrefs) (any, error) {
	if !job.TryLock() {
		return nil, fmt.Errorf("請先暫停備份與分析，再校正")
	}
	defer job.Unlock()
	dir := config().Path
	if !online() || dir == "" || !safeDir(dir) {
		return nil, fmt.Errorf("請先選擇已連線的備份磁碟")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if info().Busy || !info().Ready || !computeOK(ctx) {
		return nil, fmt.Errorf("請安裝引擎，停妥並暫停分析及 JetLink 後再校正")
	}
	key := maskKey(dir)
	if op == "ai-vsm-save" {
		if opts.Mount != key || opts.Windows == nil || !opts.Windows.valid() {
			return nil, fmt.Errorf("請重新載入原圖，確認左右側與遮罩範圍")
		}
		b, _ := json.Marshal(opts.Windows)
		if len(b) > 32760 {
			return nil, fmt.Errorf("座標過多")
		}
		cmd := exec.CommandContext(ctx, py, "-I", "-B", filepath.Join(engineDir, "vsm.py"), "--validate")
		hideWindow(cmd)
		cmd.Stdin = strings.NewReader(string(b))
		if cmd.Run() != nil {
			return nil, fmt.Errorf("側窗有重疊或過小，請重畫")
		}
		if !online() || config().Path != dir || key != maskKey(dir) {
			return nil, fmt.Errorf("備份磁碟已變更")
		}
		if e := strictDir(tripBase(dir)); e != nil {
			return nil, e
		}
		return true, atomicTripJSON(tripBase(dir), maskFile, opts.Windows)
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range list {
		name := entry.Name()
		d := filepath.Join(dir, name)
		if entry.IsDir() && valid.MatchString(name) && !regular(filepath.Join(d, receiving)) && regular(filepath.Join(d, "dcamera.hevc")) {
			ids = append(ids, name)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("沒有已下載的 dcamera.hevc，請開啟 C4 錄影並在 Mac 備份 DM")
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	name := ids[0]
	if len(items) > 0 {
		found := false
		for _, id := range ids {
			if id == items[0].S {
				name = id
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("所選片段沒有 DM 原片")
		}
	}
	file := filepath.Join(dir, name, "dcamera.hevc")
	cmd := exec.CommandContext(ctx, py, "-I", "-B", filepath.Join(engineDir, "vsm.py"), "--preview", file)
	hideWindow(cmd)
	raw, e := cmd.Output()
	var frame struct {
		Width, Height int
		JPEG          string
	}
	if e != nil || len(raw) > 6<<20 || json.Unmarshal(raw, &frame) != nil || frame.JPEG == "" || !online() || maskKey(dir) != key {
		return nil, fmt.Errorf("無法讀取此 DM 原始畫格")
	}
	prev, _ := readMask(dir)
	return map[string]any{"Frame": frame, "Segment": name, "Segments": ids, "Mount": key, "Windows": prev}, nil
}
