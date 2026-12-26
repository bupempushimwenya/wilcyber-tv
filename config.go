package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Config holds the saved settings. The JSON names match the existing config.json,
// so current files keep working.
type Config struct {
	Listen            string   `json:"listen"`
	VideoDirs         []string `json:"videoDirs"`
	SubtitleDirs      []string `json:"subtitleDirs"`
	PreferredLangs    []string `json:"preferredLangs"`
	SubtitleSize      int      `json:"subtitleSize"`
	RescanMinutes     int      `json:"rescanMinutes"`
	// OpenSubtitlesKeys are tried in order; a key that fails or runs out of
	// quota is skipped in favor of the next one until the list is exhausted.
	OpenSubtitlesKeys []string `json:"openSubtitlesKeys"`
}

func defaultConfig() Config {
	videoDirs := []string{}
	if d := strings.TrimSpace(os.Getenv("TVP_VIDEO_DIR")); d != "" {
		_ = os.MkdirAll(d, 0o755)
		videoDirs = append(videoDirs, d)
	}
	return Config{
		Listen:         "0.0.0.0:8032",
		VideoDirs:      videoDirs,
		SubtitleDirs:   []string{},
		PreferredLangs: []string{"en", "eng", "english"},
		SubtitleSize:   5,
		RescanMinutes:  10,
	}
}

func (c *Config) normalize() {
	if c.Listen == "" {
		c.Listen = "0.0.0.0:8032"
	}
	c.VideoDirs = cleanDirs(c.VideoDirs)
	c.SubtitleDirs = cleanDirs(c.SubtitleDirs)

	langs := []string{}
	for _, l := range c.PreferredLangs {
		l = strings.ToLower(strings.TrimSpace(l))
		if l != "" && !containsStr(langs, l) {
			langs = append(langs, l)
		}
	}
	c.PreferredLangs = langs

	if c.SubtitleSize < 1 {
		c.SubtitleSize = 1
	}
	if c.SubtitleSize > 14 {
		c.SubtitleSize = 14
	}
	if c.RescanMinutes < 1 {
		c.RescanMinutes = 1
	}
	c.OpenSubtitlesKeys = cleanKeys(c.OpenSubtitlesKeys)
}

// cleanKeys trims, drops empties and de-duplicates a list of API keys, keeping order.
func cleanKeys(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, k := range in {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// cleanDirs trims, cleans and de-duplicates folder paths, keeping their order.
// It does not check that the folders exist; the settings handler does that.
func cleanDirs(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, d := range in {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// validateDirs checks that every folder is absolute, exists and is a directory.
func validateDirs(label string, dirs []string) error {
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			return fmt.Errorf("%s: %q is not an absolute path", label, d)
		}
		info, err := os.Stat(d)
		if err != nil {
			return fmt.Errorf("%s: %q cannot be read (%v)", label, d, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: %q is not a folder", label, d)
		}
	}
	return nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func cloneConfig(c Config) Config {
	c.VideoDirs = append([]string{}, c.VideoDirs...)
	c.SubtitleDirs = append([]string{}, c.SubtitleDirs...)
	c.PreferredLangs = append([]string{}, c.PreferredLangs...)
	c.OpenSubtitlesKeys = append([]string{}, c.OpenSubtitlesKeys...)
	return c
}

func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	cfg.normalize()
	return cfg, nil
}

// saveConfig writes to a temporary file and renames it, so a crash never leaves a half-written file.
func saveConfig(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o660); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ConfigStore holds the live settings. Read them with Get(); change them only with Update().
type ConfigStore struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

func NewConfigStore(path string) (*ConfigStore, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := saveConfig(path, cfg); err != nil {
			return nil, err
		}
	}
	return &ConfigStore{path: path, cfg: cfg}, nil
}

// Get returns a copy of the current settings.
func (s *ConfigStore) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneConfig(s.cfg)
}

// Update applies change to a copy, normalizes it, saves it, and only then makes it live.
func (s *ConfigStore) Update(change func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneConfig(s.cfg)
	change(&next)
	next.normalize()
	if err := saveConfig(s.path, next); err != nil {
		return cloneConfig(s.cfg), err
	}
	s.cfg = next
	return cloneConfig(next), nil
}
