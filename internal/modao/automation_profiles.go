package modao

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

func resolveAutomationProfileDir(profilesRoot, tag string) (profileDir string, ephemeralDir string, err error) {
	if err := os.MkdirAll(profilesRoot, 0o700); err != nil {
		return "", "", err
	}
	pruneEphemeralProfiles(profilesRoot)
	safeTag := SafeName(tag)
	primary := filepath.Join(profilesRoot, safeTag)
	if cdp.ProfileInUse(primary) {
		isolated, allocErr := allocateEphemeralProfileDir(profilesRoot, safeTag)
		if allocErr != nil {
			return "", "", allocErr
		}
		return isolated, isolated, nil
	}
	if err := os.MkdirAll(primary, 0o700); err != nil {
		return "", "", err
	}
	return primary, "", nil
}

func allocateEphemeralProfileDir(profilesRoot, safeTag string) (string, error) {
	base := filepath.Join(profilesRoot, fmt.Sprintf("%s-ephemeral-%d", safeTag, os.Getpid()))
	if !cdp.ProfileInUse(base) {
		_ = os.RemoveAll(base)
		if err := os.MkdirAll(base, 0o700); err != nil {
			return "", err
		}
		return base, nil
	}
	for seq := 2; seq <= 32; seq++ {
		candidate := filepath.Join(profilesRoot, fmt.Sprintf("%s-%d-ephemeral-%d", safeTag, seq, os.Getpid()))
		if cdp.ProfileInUse(candidate) {
			continue
		}
		_ = os.RemoveAll(candidate)
		if err := os.MkdirAll(candidate, 0o700); err != nil {
			return "", err
		}
		return candidate, nil
	}
	return "", fmt.Errorf("无法分配可用的临时 Chrome profile 目录")
}

func pruneEphemeralProfiles(profilesRoot string) {
	entries, err := os.ReadDir(profilesRoot)
	if err != nil {
		return
	}
	const marker = "-ephemeral-"
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		idx := strings.LastIndex(name, marker)
		if idx <= 0 {
			continue
		}
		pid, err := strconv.Atoi(name[idx+len(marker):])
		if err != nil || pid <= 0 || pid == os.Getpid() || modaoProcessAlive(pid) {
			continue
		}
		candidate := filepath.Join(profilesRoot, name)
		if cdp.ProfileInUse(candidate) {
			continue
		}
		_ = os.RemoveAll(candidate)
	}
}

func cleanupEphemeralProfile(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	for range 5 {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
