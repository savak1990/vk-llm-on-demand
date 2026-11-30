package config

import (
	"testing"
	"time"
)

func TestLoadControllerModelAndSelection(t *testing.T) {
	clearControllerEnv(t)
	t.Setenv("VKLLM_MODEL_PROFILES", `[{"slots":2,"contextPerSlot":262144,"kvCacheType":"q8_0"},{"slots":2,"contextPerSlot":262144,"kvCacheType":"q8_0","cache":"hit"}]`)
	t.Setenv("VKLLM_MODEL_VRAM_PER_SLOT_MIB", "160")
	t.Setenv("VKLLM_SELECTION_GPU_ALLOW_LIST", "RTX 6000Ada, RTX PRO 5000")
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if len(c.Model.Profiles) != 2 || c.Model.Profiles[0].Cache != "any" || c.Model.Profiles[1].Cache != "hit" {
		t.Fatalf("profiles = %+v", c.Model.Profiles)
	}
	if got := c.Model.Profiles[0].Key(); got != "2x262144-q8_0" {
		t.Fatalf("Key = %q", got)
	}
	if c.Model.PerSlotMiB != 160 || c.Model.OverheadMiB != 1536 {
		t.Fatalf("vram = %+v", c.Model)
	}
	if len(c.Selection.GPUAllowList) != 2 || c.Selection.GPUAllowList[1] != "RTX PRO 5000" {
		t.Fatalf("allow-list = %q", c.Selection.GPUAllowList)
	}
	if c.Selection.VRAMMarginMiB != 2048 || c.Selection.MaxDownload != 10*time.Minute {
		t.Fatalf("selection = %+v", c.Selection)
	}
	if c.MaxHourlyPriceUSD != 0.70 {
		t.Fatalf("MaxHourlyPriceUSD = %v, want 0.70", c.MaxHourlyPriceUSD)
	}
}

func TestLoadControllerDefaultProfileAndAllowList(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if len(c.Model.Profiles) != 1 || c.Model.Profiles[0] != (Profile{Slots: 2, ContextPerSlot: 131072, KVCacheType: "q8_0", Cache: "any"}) {
		t.Fatalf("default profiles = %+v", c.Model.Profiles)
	}
	if len(c.Selection.GPUAllowList) != 12 {
		t.Fatalf("default allow-list has %d names", len(c.Selection.GPUAllowList))
	}
	if c.BootTimeout != 4*time.Minute || len(c.Selection.ExcludeCountries) != 1 || c.Selection.ExcludeCountries[0] != "CN" {
		t.Fatalf("boot timeout %v, exclude countries %q", c.BootTimeout, c.Selection.ExcludeCountries)
	}
	t.Setenv("VKLLM_SELECTION_EXCLUDE_COUNTRIES", "CN, RU")
	if c, err := LoadController(); err != nil || len(c.Selection.ExcludeCountries) != 2 || c.Selection.ExcludeCountries[1] != "RU" {
		t.Fatalf("exclude countries %q, %v", c.Selection.ExcludeCountries, err)
	}
}

func TestLoadControllerRejectsBadModelConfig(t *testing.T) {
	for _, c := range []struct{ key, val string }{
		{"VKLLM_MODEL_MAX_CONTEXT", "0"},
		{"VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16", "0"},
		{"VKLLM_MODEL_PROFILES", `[]`},
		{"VKLLM_MODEL_PROFILES", `not json`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":3,"contextPerSlot":1024,"kvCacheType":"f16"}]`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":1,"contextPerSlot":2000000,"kvCacheType":"f16"}]`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":1,"contextPerSlot":1024,"kvCacheType":"q5_0"}]`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":1,"contextPerSlot":1024,"kvCacheType":"f16","cache":"maybe"}]`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":1,"contextPerSlot":1024,"kvCacheType":"f16","extra":1}]`},
		{"VKLLM_MODEL_PROFILES", `[{"slots":1,"contextPerSlot":1024,"kvCacheType":"f16"}] junk`},
		{"VKLLM_SELECTION_MAX_DOWNLOAD", "11m"},
		{"VKLLM_SELECTION_VRAM_MARGIN_MIB", "-1"},
		{"VKLLM_LIFECYCLE_BOOT_TIMEOUT", "15m"},
		{"VKLLM_LIFECYCLE_BOOT_TIMEOUT", "30s"},
		{"VKLLM_SELECTION_EXCLUDE_COUNTRIES", "cn"},
		{"VKLLM_SELECTION_EXCLUDE_COUNTRIES", "CHN"},
		{"VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND", "-1"},
	} {
		t.Run(c.key+"="+c.val, func(t *testing.T) {
			clearControllerEnv(t)
			t.Setenv(c.key, c.val)
			if _, err := LoadController(); err == nil {
				t.Fatalf("LoadController accepted %s=%s", c.key, c.val)
			}
		})
	}
}

func TestLoadControllerRejectsEmptyAllowList(t *testing.T) {
	clearControllerEnv(t)
	t.Setenv("VKLLM_SELECTION_GPU_ALLOW_LIST", " , ")
	if _, err := LoadController(); err == nil {
		t.Fatal("LoadController accepted an empty allow-list")
	}
}

func TestLoadControllerMinDecodeTokensPerSecond(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.Model.MinDecodeTokensPerSecond != 0 {
		t.Fatalf("default = %v, want 0", c.Model.MinDecodeTokensPerSecond)
	}
	t.Setenv("VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND", "20")
	if c, err = LoadController(); err != nil || c.Model.MinDecodeTokensPerSecond != 20 {
		t.Fatalf("set = %v %v", c.Model.MinDecodeTokensPerSecond, err)
	}
}
