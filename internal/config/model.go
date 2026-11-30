package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Profile struct {
	Slots          int    `json:"slots"`
	ContextPerSlot int    `json:"contextPerSlot"`
	KVCacheType    string `json:"kvCacheType"`
	Cache          string `json:"cache,omitempty"`
}

func (p Profile) Key() string {
	return fmt.Sprintf("%dx%d-%s", p.Slots, p.ContextPerSlot, p.KVCacheType)
}

type ModelConfig struct {
	MaxContext                   int
	KVBytesPerTokenF16           int64
	PerSlotMiB                   int
	OverheadMiB                  int
	Profiles                     []Profile
	MinDecodeTokensPerSecond     float64
}

type SelectionConfig struct {
	GPUAllowList     []string
	VRAMMarginMiB    int
	MaxDownload      time.Duration
	ExcludeCountries []string
}

const defaultProfiles = `[{"slots":2,"contextPerSlot":131072,"kvCacheType":"q8_0"}]`

var defaultGPUAllowList = []string{
	"A100 PCIE", "A100 SXM4", "H100 PCIE", "H100 SXM", "H100 NVL", "L40S", "L40",
	"RTX 6000Ada", "RTX PRO 5000", "RTX PRO 6000 WS", "RTX PRO 6000 S", "RTX PRO 6000 Max-Q",
}

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

var profileCaches = map[string]bool{"any": true, "hit": true, "cacheable": true}

func loadModel() (ModelConfig, error) {
	var m ModelConfig
	var err error
	if m.MaxContext, err = envInt("VKLLM_MODEL_MAX_CONTEXT", 0); err != nil {
		return ModelConfig{}, err
	}
	if m.MaxContext < 1 {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_MAX_CONTEXT is required and must be >= 1")
	}
	kv, err := envInt("VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16", 0)
	if err != nil {
		return ModelConfig{}, err
	}
	if kv < 1 {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16 is required and must be >= 1")
	}
	m.KVBytesPerTokenF16 = int64(kv)
	if m.PerSlotMiB, err = envInt("VKLLM_MODEL_VRAM_PER_SLOT_MIB", 0); err != nil {
		return ModelConfig{}, err
	}
	if m.OverheadMiB, err = envInt("VKLLM_MODEL_VRAM_OVERHEAD_MIB", 1536); err != nil {
		return ModelConfig{}, err
	}
	if m.PerSlotMiB < 0 || m.OverheadMiB < 0 {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_VRAM_PER_SLOT_MIB and VKLLM_MODEL_VRAM_OVERHEAD_MIB must be >= 0")
	}
	raw := envString("VKLLM_MODEL_PROFILES", defaultProfiles)
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m.Profiles); err != nil {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_PROFILES: %w", err)
	}
	if dec.More() {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_PROFILES: unexpected data after the profile list")
	}
	if len(m.Profiles) < 1 || len(m.Profiles) > 4 {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_PROFILES must hold 1 to 4 profiles, got %d", len(m.Profiles))
	}
	for i := range m.Profiles {
		p := &m.Profiles[i]
		if p.Cache == "" {
			p.Cache = "any"
		}
		switch {
		case p.Slots < 1 || p.Slots > 2:
			return ModelConfig{}, fmt.Errorf("config: profile %d: slots must be 1 to 2, got %d", i, p.Slots)
		case p.ContextPerSlot < 1 || p.ContextPerSlot > m.MaxContext:
			return ModelConfig{}, fmt.Errorf("config: profile %d: contextPerSlot must be 1 to %d, got %d", i, m.MaxContext, p.ContextPerSlot)
		case !kvCacheTypes[p.KVCacheType]:
			return ModelConfig{}, fmt.Errorf("config: profile %d: kvCacheType must be f16, q8_0 or q4_0, got %q", i, p.KVCacheType)
		case !profileCaches[p.Cache]:
			return ModelConfig{}, fmt.Errorf("config: profile %d: cache must be any, hit or cacheable, got %q", i, p.Cache)
		}
	}
	if m.MinDecodeTokensPerSecond, err = envFloat("VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND", 0); err != nil {
		return ModelConfig{}, err
	}
	if m.MinDecodeTokensPerSecond < 0 {
		return ModelConfig{}, fmt.Errorf("config: VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND must be >= 0, got %v", m.MinDecodeTokensPerSecond)
	}
	return m, nil
}

func loadSelection(startupTimeout time.Duration) (SelectionConfig, error) {
	var s SelectionConfig
	var err error
	s.GPUAllowList = envStringList("VKLLM_SELECTION_GPU_ALLOW_LIST")
	if strings.TrimSpace(envString("VKLLM_SELECTION_GPU_ALLOW_LIST", "")) == "" {
		s.GPUAllowList = slices.Clone(defaultGPUAllowList)
	} else if len(s.GPUAllowList) == 0 {
		return SelectionConfig{}, fmt.Errorf("config: VKLLM_SELECTION_GPU_ALLOW_LIST must name at least one GPU")
	}
	if s.VRAMMarginMiB, err = envInt("VKLLM_SELECTION_VRAM_MARGIN_MIB", 2048); err != nil {
		return SelectionConfig{}, err
	}
	if s.VRAMMarginMiB < 0 {
		return SelectionConfig{}, fmt.Errorf("config: VKLLM_SELECTION_VRAM_MARGIN_MIB must be >= 0, got %d", s.VRAMMarginMiB)
	}
	if s.MaxDownload, err = envDuration("VKLLM_SELECTION_MAX_DOWNLOAD", 10*time.Minute); err != nil {
		return SelectionConfig{}, err
	}
	if s.MaxDownload < time.Minute || s.MaxDownload+5*time.Minute > startupTimeout {
		return SelectionConfig{}, fmt.Errorf("config: VKLLM_SELECTION_MAX_DOWNLOAD (%s) must be >= 1m and leave 5m inside VKLLM_LIFECYCLE_STARTUP_TIMEOUT (%s)", s.MaxDownload, startupTimeout)
	}
	s.ExcludeCountries = envStringList("VKLLM_SELECTION_EXCLUDE_COUNTRIES")
	if len(s.ExcludeCountries) == 0 {
		s.ExcludeCountries = []string{"CN"}
	}
	for _, cc := range s.ExcludeCountries {
		if !countryCode.MatchString(cc) {
			return SelectionConfig{}, fmt.Errorf("config: VKLLM_SELECTION_EXCLUDE_COUNTRIES: %q is not a two-letter uppercase country code", cc)
		}
	}
	return s, nil
}
