package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

//go:embed index.html
var page string
var homeDir string

type Item struct{ S, K string }
type Settings struct {
	Path   string
	Marker string
}

var job, guard sync.Mutex
var source Settings
var valid = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}--[0-9]+$")
var names = map[string][]string{"road": {"fcamera.hevc", "fcamera.ts", "fcamera.mp4"}, "wide": {"ecamera.hevc", "ecamera.ts", "ecamera.mp4"}, "driver": {"dcamera.hevc"}, "rlog": {"rlog.zst", "rlog.bz2", "rlog"}}

func hideWindow(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
func openLocal(s string) error {
	return exec.Command(filepath.Join(os.Getenv("SystemRoot"), "explorer.exe"), s).Start()
}
func saveJSON(name string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	dst := filepath.Join(homeDir, name)
	if e = os.WriteFile(dst+".new", b, 0600); e != nil {
		return e
	}
	return os.Rename(dst+".new", dst)
}
func loadJSON(name string, v any) error {
	b, e := os.ReadFile(filepath.Join(homeDir, name))
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func config() Settings      { guard.Lock(); defer guard.Unlock(); return source }
func safeDir(p string) bool { f, e := os.Lstat(p); return e == nil && f.IsDir() }

var availableSpace = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func free() int64 {
	p, err := syscall.UTF16PtrFromString(config().Path)
	if err != nil {
		return 0
	}
	var room uint64
	ok, _, _ := availableSpace.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&room)), 0, 0)
	if ok == 0 {
		return 0
	}
	return int64(room)
}
func online() bool {
	a := config()
	if !safeDir(a.Path) {
		return false
	}
	if a.Marker != "" {
		p, e := os.ReadFile(filepath.Join(a.Path, ".c4vault-id"))
		return e == nil && string(p) == a.Marker
	}
	return true
}
func usb() bool                  { return false }
func park(context.Context) error { return nil }
func pick() error {
	if !job.TryLock() {
		return fmt.Errorf("請先停止分析")
	}
	defer job.Unlock()
	c := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-STA", "-Command", `[Console]::OutputEncoding=[Text.Encoding]::UTF8; Add-Type -AssemblyName System.Windows.Forms;$p=New-Object Windows.Forms.FolderBrowserDialog;$p.Description='Select the C4 Vault folder';if($p.ShowDialog() -eq 'OK'){[Console]::Write($p.SelectedPath)}`)
	hideWindow(c)
	v, e := c.Output()
	p := strings.TrimSpace(strings.TrimPrefix(string(v), "\ufeff"))
	if e != nil || !filepath.IsAbs(p) || !safeDir(p) || strings.HasPrefix(p, `\\`) {
		return fmt.Errorf("請選擇本機或隨身碟上的 C4 Vault 資料夾")
	}
	if safeDir(filepath.Join(p, "C4 Vault")) {
		p = filepath.Join(p, "C4 Vault")
	}
	if valid.MatchString(filepath.Base(p)) {
		return fmt.Errorf("請選擇包含各片段的上一層資料夾")
	}
	marker, _ := os.ReadFile(filepath.Join(p, ".c4vault-id"))
	guard.Lock()
	defer guard.Unlock()
	source = Settings{p, string(marker)}
	return saveJSON("source.json", source)
}
func main() {
	h, _ := os.UserCacheDir()
	homeDir = filepath.Join(h, "C4Vault")
	if os.MkdirAll(homeDir, 0700) != nil {
		return
	}
	loadJSON("source.json", &source)
	startCenter()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return
	}
	host := l.Addr().String()
	var key [24]byte
	rand.Read(key[:])
	prefix := fmt.Sprintf("/%x/", key)
	origin := "http://" + host
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.Host != host || !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		op := strings.TrimPrefix(r.URL.Path, prefix)
		if op == "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, page)
			return
		}
		if r.Method != "POST" || r.Header.Get("Origin") != origin || r.Header.Get("X-Vault") != "1" {
			http.Error(w, "Forbidden", 403)
			return
		}
		var x struct {
			AI    analysisPrefs
			Items []Item
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&x) != nil {
			http.Error(w, "Bad request", 400)
			return
		}
		var v any
		var err error
		switch op {
		case "choose":
			err = pick()
			v = true
		case "quit":
			ana.Lock()
			if killAnalysis != nil {
				killAnalysis()
			}
			ana.Unlock()
			go func() { time.Sleep(500 * time.Millisecond); os.Exit(0) }()
			v = true
		default:
			v, err = centerApi(op, x.Items, x.AI)
		}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(v)
	})
	url := origin + prefix
	exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "rundll32.exe"), "url.dll,FileProtocolHandler", url).Start()
	http.Serve(l, nil)
}
func computeOK(context.Context) bool { return true }

func allowReview(context.Context, bool) bool { return true }
