package main

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
func openLocal(s string) error { return exec.Command("/usr/bin/open", s).Run() }
func hasJet(s string) bool {
	for _, v := range strings.Split(strings.ToLower(s), "\n") {
		v = strings.TrimSpace(v)
		if strings.Contains(v, "jetlink") || strings.Contains(v, "jet-link") {
			return true
		}
	}
	return false
}
func computeOK(ctx context.Context) bool {
	return allowReview(ctx, false)
}
func allowReview(ctx context.Context, road bool) bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	if road && usb() {
		v, e := link(ctx, "")
		if e == nil && v.Current == "transfer" {
			return v.good() || park(ctx) == nil
		}
	}
	c, done := context.WithTimeout(ctx, time.Second)
	defer done()
	b, e := exec.CommandContext(c, "/bin/ps", "-ax", "-o", "comm=").Output()
	if e != nil || hasJet(string(b)) {
		return false
	}
	return road || !usb() || park(ctx) == nil
}
