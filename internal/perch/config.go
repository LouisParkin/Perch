package perch

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var anthropicModel = regexp.MustCompile(`^claude-[a-z0-9-]+-[0-9][a-z0-9-]*$`)
var bedrockModel = regexp.MustCompile(`^(?:(?:us|eu|apac|global|us-gov)\.)?anthropic\.claude-[a-z0-9.-]+(?::[0-9]+)?$`)
var bedrockProfile = regexp.MustCompile(`^arn:(?:aws|aws-us-gov|aws-cn):bedrock:[a-z0-9-]+:[0-9]{12}:(?:application-inference-profile|inference-profile)/[A-Za-z0-9._:-]+$`)
var cursorModel = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)

type commands struct {
	Test  string `toml:"test,omitempty"`
	Build string `toml:"build,omitempty"`
	Lint  string `toml:"lint,omitempty"`
}

type slotSettings struct {
	Model string `toml:"model"`
	// Models is an ordered sticky pool for cursor-api-key slots. When set it
	// is the pool; otherwise Model alone is a one-element pool.
	Models []string `toml:"models,omitempty"`
	Fast   bool     `toml:"fast,omitempty"`
	// Prices are USD per million tokens.
	InputPrice      *float64 `toml:"input_price"`
	OutputPrice     *float64 `toml:"output_price"`
	CacheReadPrice  *float64 `toml:"cache_read_price"`
	CacheWritePrice *float64 `toml:"cache_write_price"`
}

type slotPrice struct {
	input, output         float64
	cacheRead, cacheWrite float64
	absoluteCache         bool
}

// listPrices are Anthropic's published list prices, in USD per million
// tokens, for the default first-party models. They apply only with an API
// key; any other model must be priced in the machine config.
var listPrices = map[string]slotPrice{
	"claude-opus-5-5":   {input: 4.00, output: 20.00},
	"claude-sonnet-5-5": {input: 2.00, output: 10.00},
	"claude-haiku-5-5":  {input: 0.10, output: 0.50},
}

// cursorListPrices are the built-in prices for Cursor models, in USD per
// million tokens. Cache read and write prices are absolute (not factors of
// input), since Cursor's pricing differs from Anthropic's.
var cursorListPrices = map[string]slotPrice{
	"composer-2.5":      {input: 0.50, output: 2.50, cacheRead: 0.20, absoluteCache: true},
	"composer-2.5-fast": {input: 3.00, output: 15.00, cacheRead: 0.50, absoluteCache: true},
	"grok-4.7":          {input: 2.00, output: 6.00, cacheRead: 0.50, absoluteCache: true},
	"claude-opus-5-5":   {input: 4.00, output: 20.00, cacheWrite: 5.00, cacheRead: 0.20, absoluteCache: true},
}

type machineConfig struct {
	Cloud struct {
		Auth      string `toml:"auth"`
		APIKeyEnv string `toml:"api_key_env"`
		Profile   string `toml:"profile"`
		Region    string `toml:"region"`
	} `toml:"cloud"`
	Slots  map[string]slotSettings `toml:"slots"`
	Budget struct {
		Cap *float64 `toml:"cap"`
	} `toml:"budget"`
	Skills struct {
		Directory string `toml:"directory"`
	} `toml:"skills"`
	// Local is nil when no Local endpoint is configured: the cloud-only Tier.
	// After load it is the general Local slot's endpoint.
	Local *localConfig `toml:"local"`

	localEndpoints map[string]*localConfig `toml:"-"`
	localSlotMap   struct {
		general, coder localSlotBinding
	} `toml:"-"`
}

const defaultLocalEndpoint = "default"

type localSlotBinding struct {
	Model    string `toml:"model"`
	Endpoint string `toml:"endpoint"`
}

type localEndpointSettings struct {
	Mode string `toml:"mode"`
	// Model is the allowlisted model perch init installs for the managed
	// colibri; empty means the default.
	Model          string         `toml:"model"`
	URL            string         `toml:"url"`
	APIKeyEnv      string         `toml:"api_key_env"`
	AllowPlainHTTP bool           `toml:"allow_plain_http"`
	TimeBudget     duration       `toml:"time_budget"`
	Thresholds     tierThresholds `toml:"thresholds"`
}

func (s localEndpointSettings) toLocalConfig() *localConfig {
	return &localConfig{
		Mode: s.Mode, Model: s.Model, URL: s.URL, APIKeyEnv: s.APIKeyEnv,
		AllowPlainHTTP: s.AllowPlainHTTP, TimeBudget: s.TimeBudget, Thresholds: s.Thresholds,
	}
}

func (l *localConfig) settings() localEndpointSettings {
	if l == nil {
		return localEndpointSettings{}
	}
	return localEndpointSettings{
		Mode: l.Mode, Model: l.Model, URL: l.URL, APIKeyEnv: l.APIKeyEnv,
		AllowPlainHTTP: l.AllowPlainHTTP, TimeBudget: l.TimeBudget, Thresholds: l.Thresholds,
	}
}

type localConfig struct {
	Mode string `toml:"mode"`
	// Model is the allowlisted model perch init installs for the managed
	// colibri; empty means the default.
	Model          string                           `toml:"model"`
	URL            string                           `toml:"url"`
	APIKeyEnv      string                           `toml:"api_key_env"`
	AllowPlainHTTP bool                             `toml:"allow_plain_http"`
	TimeBudget     duration                         `toml:"time_budget"`
	Thresholds     tierThresholds                   `toml:"thresholds"`
	Endpoints      map[string]localEndpointSettings `toml:"endpoints"`
	Slots          struct {
		General localSlotBinding `toml:"general"`
		Coder   localSlotBinding `toml:"coder"`
	} `toml:"slots"`

	// token is the managed colibri's API key, from machine state.
	token   string
	managed *managedColibri
}

// tierThresholds are the Spec's Tier conditions; zero means the default.
type tierThresholds struct {
	LightDecode float64 `toml:"light_min_decode"`
	FullPrefill float64 `toml:"full_min_prefill"`
	FullDecode  float64 `toml:"full_min_decode"`
	FullContext int     `toml:"full_min_context"`
}

type duration struct{ time.Duration }

func (d *duration) UnmarshalText(text []byte) error {
	value, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	d.Duration = value
	return nil
}

func loadConfig(path string) (machineConfig, error) {
	var config machineConfig
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return config, err
		}
		path = filepath.Join(dir, "perch", "config.toml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return config, fmt.Errorf("read machine config %s: %w", path, err)
	}
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&config); err != nil {
		return config, fmt.Errorf("parse machine config: %w", err)
	}
	if err := validateSlotModels(&config); err != nil {
		return config, err
	}
	for slot, settings := range config.Slots {
		if slot != "frontier" && slot != "workhorse" && slot != "fast" {
			return config, fmt.Errorf("unknown Cloud slot %q", slot)
		}
		if (settings.InputPrice != nil && *settings.InputPrice < 0) || (settings.OutputPrice != nil && *settings.OutputPrice < 0) {
			return config, fmt.Errorf("slots.%s prices must not be negative", slot)
		}
		if (settings.CacheReadPrice != nil && *settings.CacheReadPrice < 0) || (settings.CacheWritePrice != nil && *settings.CacheWritePrice < 0) {
			return config, fmt.Errorf("slots.%s cache prices must not be negative", slot)
		}
	}
	if err := config.normalizeLocal(); err != nil {
		return config, err
	}
	switch config.Cloud.Auth {
	case "api-key":
		if config.Cloud.APIKeyEnv == "" {
			config.Cloud.APIKeyEnv = "ANTHROPIC_API_KEY"
		}
		if !environmentName.MatchString(config.Cloud.APIKeyEnv) {
			return config, fmt.Errorf("cloud.api_key_env must be an environment variable name")
		}
		if os.Getenv(config.Cloud.APIKeyEnv) == "" {
			return config, fmt.Errorf("credential environment variable %s is empty", config.Cloud.APIKeyEnv)
		}
	case "bedrock":
		if config.Cloud.Profile == "" && config.Cloud.Region == "" {
			return config, fmt.Errorf("Bedrock requires cloud.profile or cloud.region")
		}
		if config.Cloud.Profile == "" {
			config.Cloud.Profile = "default"
		}
	case "cursor-api-key":
		if config.Cloud.APIKeyEnv == "" {
			config.Cloud.APIKeyEnv = "CURSOR_API_KEY"
		}
		if !environmentName.MatchString(config.Cloud.APIKeyEnv) {
			return config, fmt.Errorf("cloud.api_key_env must be an environment variable name")
		}
		if os.Getenv(config.Cloud.APIKeyEnv) == "" {
			return config, fmt.Errorf("credential environment variable %s is empty", config.Cloud.APIKeyEnv)
		}
	default:
		return config, fmt.Errorf("cloud.auth must be api-key, bedrock or cursor-api-key")
	}
	if config.Skills.Directory == "" {
		dir, err := skillsDirectory(pinnedSkills)
		if err != nil {
			return config, err
		}
		config.Skills.Directory = dir
	}
	if !filepath.IsAbs(config.Skills.Directory) {
		return config, fmt.Errorf("skills.directory must be the absolute path to the pinned Skills checkout")
	}
	return config, nil
}

// apiKeySlotDefaults are the Spec's slot defaults. Bedrock model IDs depend
// on the region's inference profiles, so Bedrock must configure every slot.
var apiKeySlotDefaults = map[string]string{"workhorse": "claude-sonnet-5-5", "fast": "claude-haiku-5-5"}

func validateSlotModels(config *machineConfig) error {
	frontier := config.Slots["frontier"]
	if config.Cloud.Auth != "cursor-api-key" {
		if len(frontier.Models) > 0 {
			return fmt.Errorf("slots.frontier.models is only valid with cloud.auth = \"cursor-api-key\"")
		}
		if frontier.Model == "" {
			return fmt.Errorf("machine config requires slots.frontier.model (exact model ID or inference-profile ARN)")
		}
	} else if len(config.slotPool("frontier")) == 0 {
		return fmt.Errorf("machine config requires slots.frontier.model or slots.frontier.models")
	}
	for slot, settings := range config.Slots {
		if slot != "frontier" && slot != "workhorse" && slot != "fast" {
			continue
		}
		if config.Cloud.Auth != "cursor-api-key" {
			if len(settings.Models) > 0 {
				return fmt.Errorf("slots.%s.models is only valid with cloud.auth = \"cursor-api-key\"", slot)
			}
			if err := validateOneModel(config.Cloud.Auth, slot, settings.Model); err != nil {
				return err
			}
			continue
		}
		pool := config.slotPool(slot)
		if len(settings.Models) == 0 && settings.Model == "" && slot == "frontier" {
			return fmt.Errorf("machine config requires slots.frontier.model or slots.frontier.models")
		}
		if len(settings.Models) > 0 && len(pool) == 0 {
			return fmt.Errorf("slots.%s.models must list at least one model id", slot)
		}
		for _, model := range pool {
			if model == "auto" || model == "auto-smart" {
				return fmt.Errorf("slots.%s rejects %q; Cloud slots need a concrete model id", slot, model)
			}
			if err := validateOneModel("cursor-api-key", slot, model); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateOneModel(auth, slot, model string) error {
	trimmed := strings.TrimSpace(model)
	valid := anthropicModel.MatchString(trimmed)
	if auth == "bedrock" {
		valid = bedrockModel.MatchString(trimmed) || bedrockProfile.MatchString(trimmed)
	}
	if auth == "cursor-api-key" {
		valid = cursorModel.MatchString(trimmed)
	}
	if !valid || trimmed != model {
		return fmt.Errorf("slots.%s.model must be an exact model ID or inference-profile ARN, not an alias", slot)
	}
	return nil
}

// slotPool is the ordered Cursor candidate list for a slot, or a one-element
// list from Model. Non-Cursor auth returns nil (use slot() defaults instead).
func (c machineConfig) slotPool(name string) []string {
	if c.Cloud.Auth != "cursor-api-key" {
		return nil
	}
	s := c.Slots[name]
	if len(s.Models) > 0 {
		return append([]string(nil), s.Models...)
	}
	if s.Model != "" {
		return []string{s.Model}
	}
	return nil
}

// slot is the Cloud slot's configuration: its own model, else the API-key
// default for workhorse and fast, else the frontier model. For Cursor, the
// sticky head is index 0 until runState advances it.
func (c machineConfig) slot(name string) CloudSlotConfig {
	return c.slotAt(name, 0)
}

// slotAt is slot with an explicit pool index for Cursor sticky resolution.
func (c machineConfig) slotAt(name string, index int) CloudSlotConfig {
	slot := c.frontierBase()
	if pool := c.slotPool(name); len(pool) > 0 {
		if index < 0 || index >= len(pool) {
			index = 0
		}
		slot.Model = pool[index]
	} else if model := c.Slots[name].Model; model != "" {
		slot.Model = model
	} else if c.Cloud.Auth != "cursor-api-key" {
		if model := apiKeySlotDefaults[name]; model != "" {
			slot.Model = model
		}
	}
	slot.Fast = c.Slots[name].Fast
	return slot
}

func (c machineConfig) requireSlots() error {
	if c.Cloud.Auth != "bedrock" {
		return nil
	}
	var missing []string
	for _, name := range []string{"workhorse", "fast"} {
		if c.Slots[name].Model == "" {
			missing = append(missing, "slots."+name+".model")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("Bedrock needs %s in the machine config; model IDs depend on your region's inference profiles", strings.Join(missing, " and "))
	}
	return nil
}

// requirePrices refuses a Run with an unpriced Cloud slot, since its spend
// would escape the spending cap. For Cursor pools, every candidate must be
// priced (slot override prices cover the whole pool).
func (c machineConfig) requirePrices() error {
	var missing []string
	for _, name := range []string{"frontier", "workhorse", "fast"} {
		if c.Cloud.Auth == "cursor-api-key" {
			pool := c.slotPool(name)
			if len(pool) == 0 {
				continue
			}
			if s := c.Slots[name]; s.InputPrice != nil && s.OutputPrice != nil {
				continue
			}
			for _, model := range pool {
				if _, ok := c.priceModel(name, model); ok {
					continue
				}
				missing = append(missing, fmt.Sprintf("slots.%s prices for %s", name, model))
			}
			continue
		}
		if _, ok := c.price(name); ok {
			continue
		}
		if c.Slots[name].InputPrice == nil {
			missing = append(missing, "slots."+name+".input_price")
		}
		if c.Slots[name].OutputPrice == nil {
			missing = append(missing, "slots."+name+".output_price")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	list := missing[len(missing)-1]
	if len(missing) > 1 {
		list = strings.Join(missing[:len(missing)-1], ", ") + " and " + list
	}
	return fmt.Errorf("the machine config needs %s in USD per million tokens; built-in prices cover only the default Anthropic models with auth = \"api-key\"", list)
}

// price is the slot's configured price, else the list price of its default
// model under an API key or cursor-api-key.
func (c machineConfig) price(name string) (slotPrice, bool) {
	return c.priceModel(name, c.slot(name).Model)
}

func (c machineConfig) priceModel(name, model string) (slotPrice, bool) {
	if s := c.Slots[name]; s.InputPrice != nil && s.OutputPrice != nil {
		p := slotPrice{input: *s.InputPrice, output: *s.OutputPrice}
		if s.CacheReadPrice != nil {
			p.cacheRead = *s.CacheReadPrice
			p.absoluteCache = true
		}
		if s.CacheWritePrice != nil {
			p.cacheWrite = *s.CacheWritePrice
			p.absoluteCache = true
		}
		return p, true
	}
	switch c.Cloud.Auth {
	case "cursor-api-key":
		key := model
		if s := c.Slots[name]; s.Fast {
			key = model + "-fast"
		}
		if price, ok := cursorListPrices[key]; ok {
			return price, true
		}
		if price, ok := cursorListPrices[model]; ok {
			return price, true
		}
		return slotPrice{}, false
	case "api-key":
		price, ok := listPrices[model]
		return price, ok
	}
	return slotPrice{}, false
}

func (c machineConfig) frontierBase() CloudSlotConfig {
	return CloudSlotConfig{
		Auth: c.Cloud.Auth, Model: c.slotPoolHead("frontier"),
		APIKeyEnv: c.Cloud.APIKeyEnv, Profile: c.Cloud.Profile, Region: c.Cloud.Region,
	}
}

func (c machineConfig) frontier() CloudSlotConfig {
	return c.slot("frontier")
}

func (c machineConfig) slotPoolHead(name string) string {
	if pool := c.slotPool(name); len(pool) > 0 {
		return pool[0]
	}
	return c.Slots[name].Model
}

func (c *machineConfig) normalizeLocal() error {
	if c.Local == nil {
		return nil
	}
	root := c.Local
	c.localEndpoints = map[string]*localConfig{}

	if len(root.Endpoints) == 0 {
		if root.Slots.General.Endpoint != "" || root.Slots.General.Model != "" ||
			root.Slots.Coder.Endpoint != "" || root.Slots.Coder.Model != "" {
			return fmt.Errorf("local.slots requires local.endpoints; use a legacy [local] block alone or define both")
		}
		cfg := root.settings().toLocalConfig()
		if err := cfg.validate(); err != nil {
			return err
		}
		c.localEndpoints[defaultLocalEndpoint] = cfg
		model := root.Model
		if cfg.Mode == "external" {
			model = ""
		}
		c.localSlotMap.general = localSlotBinding{Endpoint: defaultLocalEndpoint, Model: model}
		c.localSlotMap.coder = localSlotBinding{Endpoint: defaultLocalEndpoint, Model: model}
		c.Local = cfg
		return nil
	}
	if root.Mode != "" || root.URL != "" || root.Model != "" || root.APIKeyEnv != "" || root.AllowPlainHTTP ||
		root.TimeBudget.Duration != 0 || root.Thresholds != (tierThresholds{}) {
		return fmt.Errorf("local.endpoint fields belong under [local.endpoints.<name>] when local.endpoints is set")
	}
	managed := 0
	for name, settings := range root.Endpoints {
		cfg := settings.toLocalConfig()
		if err := cfg.validate(); err != nil {
			return fmt.Errorf("local.endpoints.%s: %w", name, err)
		}
		if cfg.Mode == "managed" {
			managed++
			if managed > 1 {
				return fmt.Errorf("only one local.endpoints entry may use mode = \"managed\"; #57 swaps models on a single managed colibri")
			}
		}
		c.localEndpoints[name] = cfg
	}
	// Fixed order so the first missing binding or bad endpoint name is stable.
	for _, slot := range []struct {
		name    string
		binding localSlotBinding
	}{
		{"general", root.Slots.General},
		{"coder", root.Slots.Coder},
	} {
		if slot.binding.Endpoint == "" {
			return fmt.Errorf("local.slots.%s.endpoint is required", slot.name)
		}
		if _, ok := c.localEndpoints[slot.binding.Endpoint]; !ok {
			return fmt.Errorf("local.slots.%s endpoint %q is not defined under local.endpoints", slot.name, slot.binding.Endpoint)
		}
		if slot.name == "general" {
			c.localSlotMap.general = slot.binding
		} else {
			c.localSlotMap.coder = slot.binding
		}
	}
	c.Local = c.localEndpoints[c.localSlotMap.general.Endpoint]
	return nil
}

func (c machineConfig) localSlots() (general, coder localSlotBinding, err error) {
	if c.Local == nil {
		return localSlotBinding{}, localSlotBinding{}, fmt.Errorf("no Local endpoints configured")
	}
	return c.localSlotMap.general, c.localSlotMap.coder, nil
}

func (c machineConfig) localEndpoint(name string) (*localConfig, bool) {
	ep, ok := c.localEndpoints[name]
	return ep, ok
}

func (l *localConfig) validate() error {
	if l == nil {
		return nil
	}
	switch l.Mode {
	case "external":
		endpoint, err := url.Parse(l.URL)
		if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
			endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return fmt.Errorf("local.url must be an http or https URL without credentials, such as http://gpu-box:8000")
		}
		l.URL = strings.TrimSuffix(l.URL, "/")
		if endpoint.Scheme == "http" && !isLoopbackHost(endpoint.Hostname()) && !l.AllowPlainHTTP {
			return fmt.Errorf("local.url %s sends plain HTTP to a remote host; set allow_plain_http = true to opt in, or use https or an SSH tunnel", l.URL)
		}
		if l.APIKeyEnv != "" && !environmentName.MatchString(l.APIKeyEnv) {
			return fmt.Errorf("local.api_key_env must be an environment variable name")
		}
		if l.Model != "" {
			return fmt.Errorf("local.model is for the managed colibri; an external endpoint serves its own model")
		}
	case "", "managed":
		// colibri reports its URL, and Perch gives it its own API token.
		if l.URL != "" || l.APIKeyEnv != "" {
			return fmt.Errorf("local.url and local.api_key_env are for local.mode = \"external\"; the managed colibri needs neither")
		}
		l.Mode = "managed"
	default:
		return fmt.Errorf("local.mode must be managed or external")
	}
	if l.TimeBudget.Duration < 0 {
		return fmt.Errorf("local.time_budget must not be negative")
	}
	if l.TimeBudget.Duration == 0 {
		l.TimeBudget.Duration = 60 * time.Second
	}
	t := &l.Thresholds
	if t.LightDecode < 0 || t.FullPrefill < 0 || t.FullDecode < 0 || t.FullContext < 0 {
		return fmt.Errorf("local.thresholds must not be negative")
	}
	if t.LightDecode == 0 {
		t.LightDecode = 5
	}
	if t.FullPrefill == 0 {
		t.FullPrefill = 1000
	}
	if t.FullDecode == 0 {
		t.FullDecode = 30
	}
	if t.FullContext == 0 {
		t.FullContext = 64 << 10
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redactor scrubs the configured credentials and key-like strings.
func (c machineConfig) redactor() func(string) string {
	names := []string{c.Cloud.APIKeyEnv}
	var secrets []string
	for _, ep := range c.localEndpoints {
		if ep == nil {
			continue
		}
		if ep.APIKeyEnv != "" {
			names = append(names, ep.APIKeyEnv)
		}
		if ep.token != "" {
			secrets = append(secrets, ep.token)
		}
	}
	if len(c.localEndpoints) == 0 && c.Local != nil {
		if c.Local.APIKeyEnv != "" {
			names = append(names, c.Local.APIKeyEnv)
		}
		if c.Local.token != "" {
			secrets = append(secrets, c.Local.token)
		}
	}
	return redactorWith(secrets, names...)
}
