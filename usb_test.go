package main

import "strings"

// The tests use httptest.Server instead of a USB appliance. Production builds
// exclude this file and always run the normal interface check.
func init() {
	usb = func() bool {
		if strings.HasPrefix(base, "http://127.0.0.1:") || strings.HasPrefix(base, "http://[::1]:") {
			return true
		}
		return connectedUSB()
	}
}
