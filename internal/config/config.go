// Package config reads the server's settings from the environment.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config holds every setting the server reads at startup.
type Config struct {
	Port      string // PORT, default 8080
	DataDir   string // DATA_DIR, default /data: SQLite DB and state
	MusicRoot string // MUSIC_ROOT, default /music: the music library, read-only
	BackupDir string // BACKUP_DIR, default empty (no snapshots): where DB snapshots go

	// WorkerToken is the bearer token of the analyzer's /internal API: WORKER_TOKEN, or else the one in
	// WorkerTokenFile, which the server writes on first start for an analyzer that shares the data volume.
	WorkerToken     string
	WorkerTokenFile string // WORKER_TOKEN_FILE, default $DATA_DIR/worker-token

	// ScanInterval: how often the analyzer is asked to scan the music folder (SCAN_INTERVAL, default 1h; 0 or
	// "off" for never, when something calls the scan webhook instead).
	ScanInterval time.Duration
	// ScanToken lets a script ask for a scan: POST /api/scan with "Authorization: Bearer <token>" (SCAN_TOKEN;
	// empty: only signed-in admins can).
	ScanToken string

	// TrustedProxies are the reverse proxies whose X-Forwarded-For and X-Forwarded-Proto the server believes
	// (TRUSTED_PROXIES: addresses or CIDR ranges, comma-separated). Loopback is always trusted.
	TrustedProxies []*net.IPNet
}

// DBPath is the SQLite database file. Servers from before the rename keep their ai-player.db.
func (c Config) DBPath() string {
	old := filepath.Join(c.DataDir, "ai-player.db")
	if _, err := os.Stat(old); err == nil {
		return old
	}
	return filepath.Join(c.DataDir, "pixel-radio.db")
}

// Load reads Config from the environment, applying defaults.
func Load() (Config, error) {
	c := Config{
		Port:      env("PORT", "8080"),
		DataDir:   env("DATA_DIR", "/data"),
		MusicRoot: env("MUSIC_ROOT", "/music"),
		BackupDir: os.Getenv("BACKUP_DIR"),
		ScanToken: strings.TrimSpace(os.Getenv("SCAN_TOKEN")),

		WorkerToken: strings.TrimSpace(os.Getenv("WORKER_TOKEN")),
	}
	c.WorkerTokenFile = env("WORKER_TOKEN_FILE", filepath.Join(c.DataDir, "worker-token"))
	var err error
	if c.ScanInterval, err = parseInterval(env("SCAN_INTERVAL", "1h")); err != nil {
		return c, fmt.Errorf("SCAN_INTERVAL: %w", err)
	}
	if c.TrustedProxies, err = ParseNets(os.Getenv("TRUSTED_PROXIES")); err != nil {
		return c, fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	return c, nil
}

// EnsureWorkerToken settles the worker token: WORKER_TOKEN if set, else the token file, which it creates (0600)
// with a new random token when there is none.
func (c *Config) EnsureWorkerToken() (created bool, err error) {
	if c.WorkerToken != "" {
		return false, nil
	}
	if b, err := os.ReadFile(c.WorkerTokenFile); err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			c.WorkerToken = t
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return false, err
	}
	t := hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(c.WorkerTokenFile), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(c.WorkerTokenFile, []byte(t+"\n"), 0o600); err != nil {
		return false, err
	}
	c.WorkerToken = t
	return true, nil
}

func parseInterval(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "0" || s == "off" || s == "never" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as 30m, 6h or off", s)
	}
	if d < time.Minute {
		return 0, fmt.Errorf("%s is too often: a minute at least", d)
	}
	return d, nil
}

// ParseNets reads a comma- or space-separated list of addresses and CIDR ranges.
func ParseNets(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if !strings.Contains(f, "/") {
			ip := net.ParseIP(f)
			if ip == nil {
				return nil, fmt.Errorf("%q is not an address or a CIDR range", f)
			}
			if ip.To4() != nil {
				f += "/32"
			} else {
				f += "/128"
			}
		}
		_, n, err := net.ParseCIDR(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or a CIDR range", f)
		}
		out = append(out, n)
	}
	return out, nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}
