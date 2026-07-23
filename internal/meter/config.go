package meter

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen             string           `yaml:"listen"`
	GRPCListen         string           `yaml:"grpc_listen"`
	UIListen           string           `yaml:"ui_listen"`
	ActiveSeriesWindow time.Duration    `yaml:"active_series_window"`
	PurgeInterval      time.Duration    `yaml:"purge_interval"`
	EnableHADedup      bool             `yaml:"enable_ha_dedup"`
	MaxBodyBytes       int64            `yaml:"max_body_bytes"`
	Checkpoint         CheckpointConfig `yaml:"checkpoint"`
	Facet              FacetConfig      `yaml:"facet"`
	Buckets            []BucketConfig   `yaml:"buckets"`
}

type CheckpointConfig struct {
	Enabled  bool          `yaml:"enabled"`
	Interval time.Duration `yaml:"interval"`
	Path     string        `yaml:"path"`
}

type FacetConfig struct {
	Enabled bool     `yaml:"enabled"`
	Label   string   `yaml:"label"`
	TopN    int      `yaml:"top_n"`
	Deny    []string `yaml:"deny"`
}

type BucketConfig struct {
	Name     string         `yaml:"name"`
	Matchers []LabelMatcher `yaml:"matchers"`
}

type LabelMatcher struct {
	Label  string `yaml:"label"`
	Regex  string `yaml:"regex"`
	Exists bool   `yaml:"exists"`

	re *regexp.Regexp
}

func DefaultConfig() Config {
	return Config{
		Listen:             ":4318",
		GRPCListen:         ":4317",
		UIListen:           ":12355",
		ActiveSeriesWindow: 20 * time.Minute,
		// PurgeInterval 0 → derived from active_series_window in compileConfig.
		EnableHADedup: true,
		MaxBodyBytes:  16 << 20, // 16 MiB
		Facet:         FacetConfig{Enabled: false, Label: "namespace", TopN: 50, Deny: []string{"pod", "pod_name", "instance", "container_id"}},
		Buckets: []BucketConfig{
			{Name: "node_infra", Matchers: []LabelMatcher{
				{Label: "job", Regex: "^(node-exporter|node|nodelocaldns|cadvisor|node-exporter/.*)$"},
				{Label: "__name__", Regex: "^(node_|cadvisor_|container_cpu_|container_memory_|container_network_)"},
				{Label: "job", Regex: ".*(node-exporter|cadvisor).*"},
			}},
			{Name: "k8s_control", Matchers: []LabelMatcher{
				{Label: "job", Regex: "^(kube-.*|kubernetes-.*|apiserver|kubelet|kube-state-metrics|coredns|etcd)$"},
				{Label: "namespace", Regex: "^(kube-system|kube-public|kube-node-lease|monitoring|observability|cattle-.*)$"},
				{Label: "k8s.namespace.name", Regex: "^(kube-system|kube-public|kube-node-lease|monitoring|observability|cattle-.*)$"},
				{Label: "__name__", Regex: "^(kube_|apiserver_|etcd_|coredns_|container_)"},
			}},
			{Name: "integrations", Matchers: []LabelMatcher{
				{Label: "job", Regex: "^(integrations/.*|grafana-agent|alloy)$"},
				{Label: "job", Regex: "^integration-.*"},
			}},
			{Name: "apps", Matchers: []LabelMatcher{
				{Label: "service", Exists: true},
				{Label: "service_name", Exists: true},
				{Label: "service.name", Exists: true},
				{Label: "app", Exists: true},
				{Label: "app.kubernetes.io/name", Exists: true},
			}},
			{Name: "unclassified"},
		},
	}
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		return compileConfig(cfg)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	return compileConfig(cfg)
}

func compileConfig(cfg Config) (Config, error) {
	const (
		maxBodyBytesCap       = 256 << 20 // 256 MiB
		maxFacetTopN          = 1000
		maxActiveSeriesWindow = 7 * 24 * time.Hour
		maxPurgeInterval      = time.Minute
	)

	if cfg.Listen == "" {
		cfg.Listen = ":4318"
	}
	if cfg.GRPCListen == "" {
		cfg.GRPCListen = ":4317"
	}
	// UIListen empty means disabled; non-empty must be a valid host:port.
	if cfg.UIListen != "" {
		if err := validateListenAddr("ui_listen", cfg.UIListen); err != nil {
			return Config{}, err
		}
	}
	if cfg.ActiveSeriesWindow < 0 {
		return Config{}, fmt.Errorf("active_series_window must be > 0, got %s", cfg.ActiveSeriesWindow)
	}
	if cfg.ActiveSeriesWindow == 0 {
		cfg.ActiveSeriesWindow = 20 * time.Minute
	}
	if cfg.ActiveSeriesWindow > maxActiveSeriesWindow {
		return Config{}, fmt.Errorf("active_series_window %s exceeds max %s", cfg.ActiveSeriesWindow, maxActiveSeriesWindow)
	}
	if cfg.PurgeInterval < 0 {
		return Config{}, fmt.Errorf("purge_interval must be >= 0, got %s", cfg.PurgeInterval)
	}
	if cfg.PurgeInterval == 0 {
		// ~window/60, floored at 1ms and capped at 5s — keeps AS fresh without
		// scanning on every ingest or Snapshot.
		d := cfg.ActiveSeriesWindow / 60
		if d < time.Millisecond {
			d = time.Millisecond
		}
		if d > 5*time.Second {
			d = 5 * time.Second
		}
		cfg.PurgeInterval = d
	}
	if cfg.PurgeInterval > maxPurgeInterval {
		return Config{}, fmt.Errorf("purge_interval %s exceeds max %s", cfg.PurgeInterval, maxPurgeInterval)
	}
	if cfg.MaxBodyBytes < 0 {
		return Config{}, fmt.Errorf("max_body_bytes must be >= 0, got %d", cfg.MaxBodyBytes)
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = 16 << 20
	}
	if cfg.MaxBodyBytes > maxBodyBytesCap {
		return Config{}, fmt.Errorf("max_body_bytes %d exceeds max %d", cfg.MaxBodyBytes, maxBodyBytesCap)
	}
	if cfg.Facet.TopN < 0 {
		return Config{}, fmt.Errorf("facet.top_n must be >= 0, got %d", cfg.Facet.TopN)
	}
	if cfg.Facet.TopN == 0 {
		cfg.Facet.TopN = 50
	}
	if cfg.Facet.TopN > maxFacetTopN {
		return Config{}, fmt.Errorf("facet.top_n %d exceeds max %d", cfg.Facet.TopN, maxFacetTopN)
	}
	if len(cfg.Buckets) == 0 {
		cfg.Buckets = DefaultConfig().Buckets
	}

	if err := validateListenAddr("listen", cfg.Listen); err != nil {
		return Config{}, err
	}
	if err := validateListenAddr("grpc_listen", cfg.GRPCListen); err != nil {
		return Config{}, err
	}
	if err := validateFacet(cfg.Facet); err != nil {
		return Config{}, err
	}
	if err := validateCheckpoint(cfg.Checkpoint); err != nil {
		return Config{}, err
	}

	names := map[string]struct{}{}
	for bi := range cfg.Buckets {
		if cfg.Buckets[bi].Name == "" {
			return Config{}, fmt.Errorf("bucket %d has empty name", bi)
		}
		if _, ok := names[cfg.Buckets[bi].Name]; ok {
			return Config{}, fmt.Errorf("duplicate bucket %q", cfg.Buckets[bi].Name)
		}
		names[cfg.Buckets[bi].Name] = struct{}{}
		for mi := range cfg.Buckets[bi].Matchers {
			m := &cfg.Buckets[bi].Matchers[mi]
			if m.Label == "" {
				return Config{}, fmt.Errorf("bucket %q matcher %d has empty label", cfg.Buckets[bi].Name, mi)
			}
			if m.Regex == "" && !m.Exists {
				return Config{}, fmt.Errorf("bucket %q matcher %q: set regex or exists: true", cfg.Buckets[bi].Name, m.Label)
			}
			if m.Regex != "" {
				re, err := regexp.Compile(m.Regex)
				if err != nil {
					return Config{}, fmt.Errorf("bucket %q matcher %q: %w", cfg.Buckets[bi].Name, m.Label, err)
				}
				m.re = re
			}
		}
	}

	return cfg, nil
}

func validateListenAddr(field, addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("%s %q is not a valid host:port listen address: %w", field, addr, err)
	}
	return nil
}

func validateFacet(f FacetConfig) error {
	if !f.Enabled {
		return nil
	}
	label := strings.TrimSpace(f.Label)
	if label == "" {
		return fmt.Errorf("facet.enabled is true but facet.label is empty")
	}
	for _, denied := range f.Deny {
		if strings.EqualFold(denied, label) {
			return fmt.Errorf("facet.label %q is on the deny list (high-cardinality)", label)
		}
	}
	return nil
}

func validateCheckpoint(c CheckpointConfig) error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("checkpoint.enabled is true but checkpoint.path is empty")
	}
	if c.Interval < 0 {
		return fmt.Errorf("checkpoint.interval must be >= 0, got %s", c.Interval)
	}
	return nil
}

// BucketNames returns configured source bucket names in evaluation order.
func (c Config) BucketNames() []string {
	names := make([]string, len(c.Buckets))
	for i, b := range c.Buckets {
		names[i] = b.Name
	}
	return names
}
