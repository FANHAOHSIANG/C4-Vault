package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

var legacyLink = fmt.Errorf("舊版 C4")

type linkState struct {
	OK, Network, Ready bool
	Current, Pending   string
}

func link(ctx context.Context, mode string) (linkState, error) {
	var v linkState
	if !usb() {
		return v, fmt.Errorf("等待 C4 USB 網路")
	}
	c, stop := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer stop()
	method := "GET"
	if mode != "" {
		if mode != "transfer" && mode != "normal" {
			return v, fmt.Errorf("模式無效")
		}
		method = "POST"
	}
	q, e := http.NewRequestWithContext(c, method, base+"vault/transport", nil)
	if e != nil {
		return v, e
	}
	if mode != "" {
		q.Header.Set("X-C4-Vault-Mode", mode)
	}
	r, e := client.Do(q)
	if e != nil {
		return v, fmt.Errorf("等待 C4 USB 網路")
	}
	defer r.Body.Close()
	if r.StatusCode == 404 && mode == "" {
		return v, legacyLink
	}
	if r.StatusCode == 409 {
		return v, fmt.Errorf("請確認 P 檔、完全靜止、輔助關閉且車況有效")
	}
	if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&v) != nil || !v.OK || (v.Current != "normal" && v.Current != "transfer") || mode != "" && v.Pending != mode {
		return linkState{}, fmt.Errorf("請確認 C4 已更新並透過 USB 網路連線")
	}
	return v, nil
}
func (v linkState) good() bool { return v.OK && v.Current == "transfer" && v.Network && v.Ready }

var segments struct {
	sync.Mutex
	reading, writing string
}

func pin(s string) bool {
	segments.Lock()
	defer segments.Unlock()
	if segments.writing == s && s != "" {
		return false
	}
	segments.reading = s
	return true
}
func reserve(s string) bool {
	segments.Lock()
	defer segments.Unlock()
	if segments.reading == s && s != "" {
		return false
	}
	segments.writing = s
	return true
}
