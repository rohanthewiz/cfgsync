package core

import (
	"os"
	"strings"
)

// readPlatformID is systemd's machine ID, or D-Bus's older copy of it:
// generated once at install, unique per installation.
func readPlatformID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}
