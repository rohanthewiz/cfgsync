package core

import (
	"os/exec"
	"regexp"
)

// reIOPlatformUUID picks the hardware UUID out of ioreg's listing:
//
//	"IOPlatformUUID" = "1A2B3C4D-…"
var reIOPlatformUUID = regexp.MustCompile(`"IOPlatformUUID" = "([0-9A-Fa-f-]+)"`)

// readPlatformID is macOS's hardware UUID. It survives an OS reinstall and
// differs between two Macs of the same model, which is exactly what the
// name-clash check needs to tell them apart. About 10 ms; MachineID caches
// it for the life of the process.
func readPlatformID() string {
	out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return ""
	}
	if m := reIOPlatformUUID.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return ""
}
