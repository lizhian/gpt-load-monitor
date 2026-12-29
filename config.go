package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gpt-load-monitor/internal/jsondoc"
	"gpt-load-monitor/internal/subscription"
)

const defaultAutoWeightInterval = 30 * time.Minute

type config struct {
	addr                     string
	baseURL                  string
	upstreamKey              string
	password                 string
	sessionKey               string
	secureCookie             bool
	autoWeightEnabled        bool
	autoWeightInterval       time.Duration
	configFile               string
	fastModeConfigFile       string
	resetCreditPolicyFile    string
	modelDetectEndpointURL   string
	modelDetectConfigFile    string
	modelDetectDataCacheFile string
	modelDetectDataDir       string
	monthlyPrices            map[string]float64
}

// The detection override owns the bank directory when it is set. A local
// bank does not use a cache file, even if a path was supplied.
func (cfg config) bankCacheFile() string {
	if cfg.modelDetectDataDir != "" {
		return ""
	}
	if cfg.modelDetectDataCacheFile != "" {
		return cfg.modelDetectDataCacheFile
	}
	if file := cmp.Or(cfg.modelDetectConfigFile, cfg.configFile); file != "" {
		dir, _ := filepath.Split(file)
		return dir + "lmfpd-data.bin"
	}
	return filepath.Join(os.TempDir(), "lmfpd-data.bin")
}

// Compare existing files by identity. For missing targets, compare the
// nearest existing ancestor and the remaining names. Split preserves the
// kernel's resolution order for paths such as link/../new/settings.json.
type storageTarget struct {
	name, ancestor, suffix string
	info                   os.FileInfo
}

func resolveStorageTarget(name, path string) (storageTarget, error) {
	target := storageTarget{name: name, ancestor: filepath.FromSlash(path)}
	for {
		info, err := os.Stat(target.ancestor)
		if err == nil {
			target.info = info
			return target, nil
		}
		prefix := strings.TrimRight(target.ancestor, string(filepath.Separator))
		dir, leaf := filepath.Split(prefix)
		if !errors.Is(err, os.ErrNotExist) || leaf == "" || leaf == ".." {
			return storageTarget{}, fmt.Errorf("resolve %s: %w", name, err)
		}
		// A dangling link can start resolving to another writer's directory
		// after its first save. Only ordinary missing components are safe.
		if _, linkErr := os.Lstat(prefix); !errors.Is(linkErr, os.ErrNotExist) {
			return storageTarget{}, fmt.Errorf("resolve %s: %w", name, err)
		}
		target.ancestor = cmp.Or(dir, ".")
		target.suffix = filepath.Join(leaf, target.suffix)
	}
}

// Existing objects use file identity. For missing names the volume's
// rules can differ from the OS default and from Go's Unicode version.
func (a storageTarget) matches(b storageTarget) (bool, error) {
	if !os.SameFile(a.info, b.info) {
		return false, nil
	}
	return sameStorageName(a.ancestor, a.suffix, b.suffix)
}

func sameStorageName(dir, a, b string) (same bool, err error) {
	if a == b {
		return true, nil
	}
	sep := string(filepath.Separator)
	if a == "" || b == "" || strings.Count(a, sep) != strings.Count(b, sep) {
		return false, nil
	}
	// Distinct plain ASCII names need no I/O unless only case differs.
	if strings.IndexFunc(a+b, func(r rune) bool { return r > 127 }) < 0 && !strings.EqualFold(a, b) {
		return false, nil
	}

	// Ask the actual volume about ambiguous names, using a private
	// directory and no user files. Root confines both names to the probe.
	// Keep this shorter than the atomic writer's temporary file name.
	tmp, err := os.MkdirTemp(dir, ".mon-")
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if err := root.MkdirAll(a, 0700); err != nil {
		return false, err
	}
	_, err = root.Stat(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Different formats must never write the same file. Only CONFIG_FILE can
// combine policies, by leaving their individual overrides empty.
func (cfg config) validateStoragePaths() error {
	if !cfg.autoWeightEnabled {
		return nil
	}
	var owners []storageTarget
	for _, f := range []struct{ name, path string }{
		{"CONFIG_FILE", cfg.configFile},
		{"FAST_MODE_CONFIG_FILE", cfg.fastModeConfigFile},
		{"RESET_CREDIT_POLICY_FILE", cfg.resetCreditPolicyFile},
		{"MODEL_DETECT_CONFIG_FILE", cfg.modelDetectConfigFile},
		{"MODEL_DETECT_DATA_CACHE_FILE", cfg.bankCacheFile()},
	} {
		if f.path == "" {
			continue
		}
		target, err := resolveStorageTarget(f.name, f.path)
		if err != nil {
			return err
		}
		for _, other := range owners {
			same, err := other.matches(target)
			if err != nil {
				return fmt.Errorf("compare %s and %s: %w", other.name, f.name, err)
			}
			if same {
				return fmt.Errorf("%s and %s must use different files", other.name, f.name)
			}
		}
		owners = append(owners, target)
	}
	return nil
}

func normalizeHTTPBaseURL(raw, envName string) (string, error) {
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return "", errors.New(envName + " must be an HTTP(S) base URL")
	}
	return strings.TrimRight(base.String(), "/"), nil
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		addr:                     getenv("ADDR"),
		baseURL:                  getenv("GPT_LOAD_BASE_URL"),
		upstreamKey:              strings.TrimSpace(getenv("GPT_LOAD_AUTH_KEY")),
		password:                 getenv("VIEWER_PASSWORD"),
		sessionKey:               getenv("SESSION_SECRET"),
		autoWeightEnabled:        true,
		autoWeightInterval:       defaultAutoWeightInterval,
		configFile:               strings.TrimSpace(getenv("CONFIG_FILE")),
		fastModeConfigFile:       strings.TrimSpace(getenv("FAST_MODE_CONFIG_FILE")),
		resetCreditPolicyFile:    strings.TrimSpace(getenv("RESET_CREDIT_POLICY_FILE")),
		modelDetectEndpointURL:   strings.TrimSpace(getenv("MODEL_DETECT_ENDPOINT_URL")),
		modelDetectConfigFile:    strings.TrimSpace(getenv("MODEL_DETECT_CONFIG_FILE")),
		modelDetectDataCacheFile: strings.TrimSpace(getenv("MODEL_DETECT_DATA_CACHE_FILE")),
		modelDetectDataDir:       strings.TrimSpace(getenv("MODEL_DETECT_DATA_DIR")),
	}
	if cfg.addr == "" {
		cfg.addr = "127.0.0.1:8080"
	}
	if cfg.baseURL == "" {
		return cfg, errors.New("set GPT_LOAD_BASE_URL")
	}
	var err error
	cfg.baseURL, err = normalizeHTTPBaseURL(cfg.baseURL, "GPT_LOAD_BASE_URL")
	if err != nil {
		return cfg, err
	}
	if cfg.modelDetectEndpointURL != "" {
		cfg.modelDetectEndpointURL, err = normalizeHTTPBaseURL(cfg.modelDetectEndpointURL, "MODEL_DETECT_ENDPOINT_URL")
		if err != nil {
			return cfg, err
		}
	} else {
		cfg.modelDetectEndpointURL = cfg.baseURL
	}
	// The SDK interprets HTTP sources as mirrors. This setting promises
	// a local-only bank, so never pass a remote location as a directory.
	if scheme, _, ok := strings.Cut(cfg.modelDetectDataDir, "://"); ok && (strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")) {
		return cfg, errors.New("MODEL_DETECT_DATA_DIR must be a local directory")
	}
	if cfg.upstreamKey == "" || cfg.password == "" || len(cfg.sessionKey) < 32 {
		return cfg, errors.New("set GPT_LOAD_AUTH_KEY, VIEWER_PASSWORD, and SESSION_SECRET (at least 32 characters)")
	}
	if value := getenv("COOKIE_SECURE"); value != "" {
		cfg.secureCookie, err = strconv.ParseBool(value)
		if err != nil {
			return cfg, errors.New("COOKIE_SECURE must be true or false")
		}
	}
	if value := getenv("AUTO_WEIGHT_ENABLED"); value != "" {
		cfg.autoWeightEnabled, err = strconv.ParseBool(value)
		if err != nil {
			return cfg, errors.New("AUTO_WEIGHT_ENABLED must be true or false")
		}
	}
	if value := getenv("AUTO_WEIGHT_INTERVAL"); value != "" {
		cfg.autoWeightInterval, err = time.ParseDuration(value)
		if err != nil || cfg.autoWeightInterval <= 0 {
			return cfg, errors.New("AUTO_WEIGHT_INTERVAL must be a positive duration")
		}
	}
	cfg.monthlyPrices, err = subscriptionPrices(getenv("SUBSCRIPTION_MONTHLY_PRICES"))
	return cfg, err
}

func subscriptionPrices(raw string) (map[string]float64, error) {
	prices := map[string]float64{"plus": 20, "pro100": 100, "pro200": 200}
	if strings.TrimSpace(raw) == "" {
		return prices, nil
	}
	var overrides map[string]float64
	if err := jsondoc.Unmarshal([]byte(raw), &overrides); err != nil || overrides == nil {
		return nil, errors.New("SUBSCRIPTION_MONTHLY_PRICES must be a JSON object of monthly USD prices")
	}
	seen := make(map[string]float64)
	for name, price := range overrides {
		key := subscription.PlanKey(name)
		if key == "" || price <= 0 {
			return nil, errors.New("SUBSCRIPTION_MONTHLY_PRICES requires nonempty plan names and positive prices")
		}
		if previous, ok := seen[key]; ok && previous != price {
			return nil, errors.New("SUBSCRIPTION_MONTHLY_PRICES has conflicting prices for the same plan")
		}
		seen[key] = price
		prices[key] = price
	}
	return prices, nil
}
