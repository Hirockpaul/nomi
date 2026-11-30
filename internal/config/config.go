// Package config loads and validates Nomi configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Hirockpaul/nomi/internal/policy"
	"gopkg.in/yaml.v3"
)

// Config is the on-disk configuration (~/.nomi/config.yaml).
type Config struct {
	// DataDir holds all Nomi state.
	DataDir string `yaml:"data_dir"`
	// Socket is the unix socket the daemon listens on.
	Socket string `yaml:"socket"`
	// SocketGroup, if set, makes the API socket group-accessible (mode 0660,
	// group owned) so a separate OS user can run the daemon while members of
	// this group administer it. Requires an administrator passphrase
	// (`nomi admin init`): the daemon refuses to start otherwise.
	SocketGroup string `yaml:"socket_group"`
	// LogLevel is one of debug, info, warn, error.
	LogLevel string `yaml:"log_level"`
	// GuestImage is the Docker image used for agent computers.
	GuestImage string `yaml:"guest_image"`
	// Egress routes agent network access through the egress proxy (default
	// true). When false, agent computers have no network at all.
	Egress bool `yaml:"egress"`
	// ApprovalTimeoutSec is how long a request waits for a human decision.
	ApprovalTimeoutSec int `yaml:"approval_timeout_sec"`
	// DashboardPort is the loopback TCP port of the web dashboard (0 disables it).
	DashboardPort int `yaml:"dashboard_port"`
	// Runtime is "docker" (default; shares the host kernel, trusted agents
	// only) or "firecracker" (microVMs with their own kernel and no network
	// device; needs KVM, see scripts/install-firecracker.sh).
	Runtime string `yaml:"runtime"`
	// DefaultNetwork is the network preset new computers get when `nomi agent
	// create` is not told otherwise: "none" (default), "web-dev" or "open". See
	// `nomi network presets`. A computer's own policy always wins.
	DefaultNetwork string `yaml:"default_network"`
	// CheckpointBrowser is what a checkpoint keeps of the browser profile:
	// "no_logins" (default: cookies, saved logins and site storage are left out,
	// so checkpoints do not become extra plaintext copies of logged-in sessions),
	// "full", or "none". Docker mode only: Firecracker keeps the profile on the
	// computer's own disk, which a checkpoint snapshots as a whole.
	CheckpointBrowser string `yaml:"checkpoint_browser"`
	// Firecracker sizing (ignored for docker).
	FirecrackerMemoryMB int `yaml:"firecracker_memory_mb"`
	FirecrackerVCPUs    int `yaml:"firecracker_vcpus"`
	FirecrackerDataMB   int `yaml:"firecracker_data_mb"`

	// Backups (see `nomi backup`). Backups are encrypted to a public key kept
	// on this machine; only the human-held backup key opens them.
	// BackupDir is where backups are written (default <data dir>/backups,
	// which is not on a separate disk: set BackupExternal for that).
	BackupDir string `yaml:"backup_dir"`
	// BackupExternal lists extra directories (another disk, a mounted share)
	// every backup is copied to and checked.
	BackupExternal []string `yaml:"backup_external"`
	// BackupKeepLast and BackupKeepDays are the retention rules: the newest
	// BackupKeepLast backups are always kept, plus anything younger than
	// BackupKeepDays days.
	BackupKeepLast int `yaml:"backup_keep_last"`
	BackupKeepDays int `yaml:"backup_keep_days"`
	// BackupIntervalHours makes the daemon back up on a schedule (0 = manual only).
	BackupIntervalHours int `yaml:"backup_interval_hours"`
}

// DefaultDir returns the default data directory (~/.nomi).
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".nomi"), nil
}

// Default returns the configuration used when no file exists.
func Default(dataDir string) Config {
	return Config{
		DataDir:             dataDir,
		Socket:              filepath.Join(dataDir, "nomid.sock"),
		LogLevel:            "info",
		GuestImage:          "nomi-guest:dev",
		Egress:              true,
		ApprovalTimeoutSec:  120,
		DashboardPort:       7878,
		Runtime:             "docker",
		CheckpointBrowser:   "no_logins",
		DefaultNetwork:      "none",
		FirecrackerMemoryMB: 1024,
		FirecrackerVCPUs:    2,
		FirecrackerDataMB:   4096,
		BackupDir:           filepath.Join(dataDir, "backups"),
		BackupKeepLast:      7,
		BackupKeepDays:      30,
	}
}

// Path returns the config file path inside dataDir.
func Path(dataDir string) string { return filepath.Join(dataDir, "config.yaml") }

// Load reads config from dataDir. A missing file yields defaults.
func Load(dataDir string) (Config, error) {
	cfg := Default(dataDir)
	b, err := os.ReadFile(Path(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, cfg.Validate()
	}
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return cfg, fmt.Errorf("parse %s: %w", Path(dataDir), err)
	}
	return cfg, cfg.Validate()
}

// Validate checks the configuration for problems.
func (c Config) Validate() error {
	if c.DataDir == "" {
		return errors.New("config: data_dir must not be empty")
	}
	if !filepath.IsAbs(c.DataDir) {
		return fmt.Errorf("config: data_dir must be an absolute path, got %q", c.DataDir)
	}
	if c.Socket == "" {
		return errors.New("config: socket must not be empty")
	}
	// unix socket paths are limited to ~108 bytes on Linux.
	if len(c.Socket) > 100 {
		return fmt.Errorf("config: socket path too long (%d bytes, max 100)", len(c.Socket))
	}
	if c.ApprovalTimeoutSec < 5 || c.ApprovalTimeoutSec > 3600 {
		return fmt.Errorf("config: approval_timeout_sec must be between 5 and 3600, got %d", c.ApprovalTimeoutSec)
	}
	if c.DashboardPort != 0 && (c.DashboardPort < 1024 || c.DashboardPort > 65535) {
		return fmt.Errorf("config: dashboard_port must be 0 (disabled) or between 1024 and 65535, got %d", c.DashboardPort)
	}
	if c.BackupKeepLast < 1 || c.BackupKeepDays < 0 || c.BackupIntervalHours < 0 || c.BackupIntervalHours > 24*365 {
		return errors.New("config: backup_keep_last must be >= 1, backup_keep_days >= 0 and backup_interval_hours between 0 and 8760")
	}
	if c.BackupDir != "" && !filepath.IsAbs(c.BackupDir) {
		return fmt.Errorf("config: backup_dir must be an absolute path, got %q", c.BackupDir)
	}
	for _, d := range c.BackupExternal {
		if !filepath.IsAbs(d) {
			return fmt.Errorf("config: backup_external entries must be absolute paths, got %q", d)
		}
		if rel, err := filepath.Rel(c.DataDir, d); err == nil && !strings.HasPrefix(rel, "..") {
			return fmt.Errorf("config: backup_external %q is inside the data directory, so it is not external", d)
		}
	}
	switch c.Runtime {
	case "docker", "firecracker":
	default:
		return fmt.Errorf("config: runtime must be docker or firecracker, got %q", c.Runtime)
	}
	if !policy.ValidPreset(c.DefaultNetwork) {
		return fmt.Errorf("config: default_network must be one of %s, got %q", strings.Join(policy.PresetNames(), ", "), c.DefaultNetwork)
	}
	switch c.CheckpointBrowser {
	case "no_logins", "full", "none":
	default:
		return fmt.Errorf("config: checkpoint_browser must be no_logins, full or none, got %q", c.CheckpointBrowser)
	}
	if c.FirecrackerMemoryMB < 256 || c.FirecrackerMemoryMB > 65536 {
		return fmt.Errorf("config: firecracker_memory_mb must be between 256 and 65536, got %d", c.FirecrackerMemoryMB)
	}
	if c.FirecrackerVCPUs < 1 || c.FirecrackerVCPUs > 32 {
		return fmt.Errorf("config: firecracker_vcpus must be between 1 and 32, got %d", c.FirecrackerVCPUs)
	}
	if c.FirecrackerDataMB < 256 {
		return fmt.Errorf("config: firecracker_data_mb must be at least 256, got %d", c.FirecrackerDataMB)
	}
	if c.GuestImage == "" {
		return errors.New("config: guest_image must not be empty")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("config: log_level must be debug, info, warn or error, got %q", c.LogLevel)
	}
	return nil
}

// Init creates the data directory (mode 0700) and a default config file if absent.
// It reports whether a new config file was written.
func Init(dataDir string) (bool, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", dataDir, err)
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return false, fmt.Errorf("chmod %s: %w", dataDir, err)
	}
	p := Path(dataDir)
	if _, err := os.Stat(p); err == nil {
		return false, nil
	}
	b, err := yaml.Marshal(Default(dataDir))
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return false, fmt.Errorf("write %s: %w", p, err)
	}
	return true, nil
}
