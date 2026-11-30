package config

import (
	"testing"
	"time"
)

func clearControllerEnv(t *testing.T) {
	for _, k := range []string{
		"VKLLM_LIFECYCLE_PROVISIONING_MODE",
		"VKLLM_PROVIDER_FILTER_NUM_GPUS",
		"VKLLM_PROVIDER_FILTER_MIN_CPU_CORES", "VKLLM_PROVIDER_FILTER_MIN_CPU_RAM_GB",
		"VKLLM_PROVIDER_FILTER_MIN_DISK_GB", "VKLLM_PROVIDER_FILTER_MIN_RELIABILITY",
		"VKLLM_PROVIDER_FILTER_MIN_INET_DOWN_MBPS", "VKLLM_PROVIDER_FILTER_MIN_DISK_BW_MBPS",
		"VKLLM_PROVIDER_FILTER_MIN_CUDA_VERSION", "VKLLM_PROVIDER_FILTER_GEOLOCATION",
		"VKLLM_LIFECYCLE_IDLE_SHUTDOWN_ENABLED", "VKLLM_LIFECYCLE_IDLE_SHUTDOWN_TIMEOUT",
		"VKLLM_LIFECYCLE_SHUTDOWN_DRAIN_TIMEOUT", "VKLLM_LIFECYCLE_SHUTDOWN_ALLOW_FORCE",
		"VKLLM_LIFECYCLE_STARTUP_TIMEOUT", "VKLLM_LIFECYCLE_SAFETY_MAX_HOURLY_PRICE_USD",
		"VKLLM_LIFECYCLE_SAFETY_MAX_LIFETIME", "VKLLM_LIFECYCLE_SAFETY_MAX_INSTANCE_SPEND_USD",
		"VKLLM_LIFECYCLE_SAFETY_MAX_PROVISION_ATTEMPTS_PER_HOUR",
		"VKLLM_LIFECYCLE_SAFETY_MAX_DOWNLOAD_PRICE_USD_PER_GB", "VKLLM_LIFECYCLE_SAFETY_MAX_STORAGE_PRICE_USD_PER_GB_MONTH", "VKLLM_LIFECYCLE_SAFETY_MAX_DISK_GB",
		"VKLLM_CONTROLLER_RECONCILE_INTERVAL",
		"VKLLM_TUNNEL_DIALER", "VKLLM_TUNNEL_DIRECT_ADDR",
		"VKLLM_CACHE_MAX_CACHES", "VKLLM_CACHE_RETENTION", "VKLLM_CACHE_PREFER_THRESHOLD", "VKLLM_CACHE_MAX_STORAGE_PRICE_USD_PER_GB_MONTH",
		"VKLLM_MODEL_MAX_CONTEXT", "VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16",
		"VKLLM_MODEL_VRAM_PER_SLOT_MIB", "VKLLM_MODEL_VRAM_OVERHEAD_MIB", "VKLLM_MODEL_PROFILES",
		"VKLLM_SELECTION_GPU_ALLOW_LIST", "VKLLM_SELECTION_VRAM_MARGIN_MIB", "VKLLM_SELECTION_MAX_DOWNLOAD",
		"VKLLM_LIFECYCLE_BOOT_TIMEOUT", "VKLLM_SELECTION_EXCLUDE_COUNTRIES",
		"VKLLM_PROVIDER_RENTAL_TYPE", "VKLLM_PROVIDER_RENTAL_BID_MARGIN_PERCENT",
		"VKLLM_ONDEMAND_PREWARM_FIRST_IDLE_WINDOW",
		"VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("VKLLM_MODEL_MAX_CONTEXT", "1048576")
	t.Setenv("VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16", "32768")
}

func TestLoadControllerDefaults(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.ProvisioningMode != "explicit" {
		t.Errorf("ProvisioningMode = %q, want explicit", c.ProvisioningMode)
	}
	if c.ProviderFilter.NumGPUs != 1 || c.ProviderFilter.MinCPUCores != 8 {
		t.Errorf("ProviderFilter = %+v", c.ProviderFilter)
	}
	if c.ProviderFilter.MinReliability != 0.95 || c.ProviderFilter.MinCUDA != 12.8 {
		t.Errorf("ProviderFilter floats = %+v", c.ProviderFilter)
	}
	if c.ProviderFilter.Geolocation != nil {
		t.Errorf("Geolocation = %v, want nil", c.ProviderFilter.Geolocation)
	}
	if !c.IdleShutdownEnabled || c.IdleShutdownTimeout != 30*time.Minute {
		t.Errorf("idle shutdown = %v %v", c.IdleShutdownEnabled, c.IdleShutdownTimeout)
	}
	if c.ShutdownDrainTimeout != 60*time.Second || c.ShutdownAllowForce {
		t.Errorf("shutdown drain/force = %v %v", c.ShutdownDrainTimeout, c.ShutdownAllowForce)
	}
	if c.StartupTimeout != 15*time.Minute {
		t.Errorf("StartupTimeout = %v", c.StartupTimeout)
	}
	if c.MaxHourlyPriceUSD != 0.70 || c.MaxLifetime != 12*time.Hour || c.MaxInstanceSpendUSD != 0 || c.MaxProvisionAttemptsPerHour != 10 {
		t.Errorf("safety fields = %+v", c)
	}
	if c.ReconcileInterval != 60*time.Second {
		t.Errorf("ReconcileInterval = %v", c.ReconcileInterval)
	}
	if c.TunnelDialer != "ssh" || c.TunnelDirectAddr != "" {
		t.Errorf("tunnel = %q %q", c.TunnelDialer, c.TunnelDirectAddr)
	}
}

func TestLoadControllerOverrides(t *testing.T) {
	clearControllerEnv(t)
	t.Setenv("VKLLM_LIFECYCLE_IDLE_SHUTDOWN_TIMEOUT", "45m")
	t.Setenv("VKLLM_LIFECYCLE_SAFETY_MAX_HOURLY_PRICE_USD", "1.25")
	t.Setenv("VKLLM_PROVIDER_FILTER_NUM_GPUS", "2")
	t.Setenv("VKLLM_LIFECYCLE_SHUTDOWN_ALLOW_FORCE", "true")
	t.Setenv("VKLLM_PROVIDER_FILTER_GEOLOCATION", "US, DE ,")
	t.Setenv("VKLLM_TUNNEL_DIALER", "direct")
	t.Setenv("VKLLM_TUNNEL_DIRECT_ADDR", "127.0.0.1:9000")

	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.IdleShutdownTimeout != 45*time.Minute {
		t.Errorf("IdleShutdownTimeout = %v", c.IdleShutdownTimeout)
	}
	if c.MaxHourlyPriceUSD != 1.25 {
		t.Errorf("MaxHourlyPriceUSD = %v", c.MaxHourlyPriceUSD)
	}
	if c.ProviderFilter.NumGPUs != 2 {
		t.Errorf("NumGPUs = %v", c.ProviderFilter.NumGPUs)
	}
	if !c.ShutdownAllowForce {
		t.Error("ShutdownAllowForce = false, want true")
	}
	if want := []string{"US", "DE"}; len(c.ProviderFilter.Geolocation) != 2 || c.ProviderFilter.Geolocation[0] != want[0] || c.ProviderFilter.Geolocation[1] != want[1] {
		t.Errorf("Geolocation = %v, want %v", c.ProviderFilter.Geolocation, want)
	}
	if c.TunnelDialer != "direct" || c.TunnelDirectAddr != "127.0.0.1:9000" {
		t.Errorf("tunnel = %q %q", c.TunnelDialer, c.TunnelDirectAddr)
	}
}

func TestLoadControllerInvalidTunnelDialer(t *testing.T) {
	clearControllerEnv(t)
	t.Setenv("VKLLM_TUNNEL_DIALER", "bogus")
	if _, err := LoadController(); err == nil {
		t.Fatal("LoadController: want error for invalid VKLLM_TUNNEL_DIALER, got nil")
	}
}

func TestLoadControllerMalformedDuration(t *testing.T) {
	clearControllerEnv(t)
	t.Setenv("VKLLM_LIFECYCLE_IDLE_SHUTDOWN_TIMEOUT", "not-a-duration")
	if _, err := LoadController(); err == nil {
		t.Fatal("LoadController: want error for malformed duration, got nil")
	}
}

func TestLoadControllerDemandGrace(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.DemandGrace != 60*time.Second {
		t.Fatalf("DemandGrace %v, want 60s", c.DemandGrace)
	}
}

func TestLoadControllerRejectsNonPositiveDemandGrace(t *testing.T) {
	for _, v := range []string{"0s", "-1s"} {
		clearControllerEnv(t)
		t.Setenv("VKLLM_ONDEMAND_DEMAND_GRACE", v)
		if _, err := LoadController(); err == nil {
			t.Fatalf("LoadController: want error for VKLLM_ONDEMAND_DEMAND_GRACE=%s, got nil", v)
		}
	}
}

func TestLoadControllerCostCapDefaults(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.MaxDownloadPriceUSDPerGB != 0.10 || c.MaxStoragePriceUSDPerGBMonth != 1.00 || c.MaxDiskGB != 200 {
		t.Fatalf("caps = %v %v %v, want 0.10 1.00 200", c.MaxDownloadPriceUSDPerGB, c.MaxStoragePriceUSDPerGBMonth, c.MaxDiskGB)
	}
}

func TestLoadControllerRejectsBadCostCaps(t *testing.T) {
	const dl, st, disk = "VKLLM_LIFECYCLE_SAFETY_MAX_DOWNLOAD_PRICE_USD_PER_GB", "VKLLM_LIFECYCLE_SAFETY_MAX_STORAGE_PRICE_USD_PER_GB_MONTH", "VKLLM_LIFECYCLE_SAFETY_MAX_DISK_GB"
	for _, c := range []struct{ key, val string }{
		{dl, "0"}, {dl, "-1"}, {dl, "NaN"}, {dl, "+Inf"},
		{st, "0"}, {st, "-1"}, {st, "NaN"}, {st, "+Inf"},
		{disk, "59"}, // below the default minDiskGB of 60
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

func TestLoadControllerCacheDefaults(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	want := CacheConfig{MaxCaches: 1, Retention: 72 * time.Hour, PreferThreshold: 0.15, MaxStoragePriceUSDPerGBMonth: 0.40}
	if c.Cache != want {
		t.Fatalf("Cache = %+v, want %+v", c.Cache, want)
	}
}

func TestLoadControllerCacheValidation(t *testing.T) {
	for _, bad := range []struct{ key, val string }{
		{"VKLLM_CACHE_MAX_CACHES", "-1"}, {"VKLLM_CACHE_MAX_CACHES", "4"},
		{"VKLLM_CACHE_RETENTION", "0s"}, {"VKLLM_CACHE_PREFER_THRESHOLD", "1"},
		{"VKLLM_CACHE_PREFER_THRESHOLD", "-0.1"}, {"VKLLM_CACHE_MAX_STORAGE_PRICE_USD_PER_GB_MONTH", "0"},
	} {
		clearControllerEnv(t)
		t.Setenv(bad.key, bad.val)
		if _, err := LoadController(); err == nil {
			t.Fatalf("%s=%s: want an error", bad.key, bad.val)
		}
	}
}

func TestLoadControllerRejectsBadDiskCaps(t *testing.T) {
	const minKey, maxKey = "VKLLM_PROVIDER_FILTER_MIN_DISK_GB", "VKLLM_LIFECYCLE_SAFETY_MAX_DISK_GB"
	for name, env := range map[string]map[string]string{
		"min=0,max=0":  {minKey: "0", maxKey: "0"},
		"min=0,max=-5": {minKey: "0", maxKey: "-5"},
		"min=-1":       {minKey: "-1"},
	} {
		t.Run(name, func(t *testing.T) {
			clearControllerEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := LoadController(); err == nil {
				t.Fatalf("LoadController accepted %v", env)
			}
		})
	}
}

func TestLoadControllerRental(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if c.RentalType != "ondemand" || c.BidMarginPercent != 10 {
		t.Fatalf("defaults = %q %d, want ondemand 10", c.RentalType, c.BidMarginPercent)
	}
	t.Setenv("VKLLM_PROVIDER_RENTAL_TYPE", "interruptible")
	t.Setenv("VKLLM_PROVIDER_RENTAL_BID_MARGIN_PERCENT", "25")
	if c, err = LoadController(); err != nil || c.RentalType != "interruptible" || c.BidMarginPercent != 25 {
		t.Fatalf("set = %q %d %v", c.RentalType, c.BidMarginPercent, err)
	}
	for _, bad := range [][2]string{{"VKLLM_PROVIDER_RENTAL_TYPE", "bid"}, {"VKLLM_PROVIDER_RENTAL_BID_MARGIN_PERCENT", "101"}, {"VKLLM_PROVIDER_RENTAL_BID_MARGIN_PERCENT", "-1"}} {
		t.Run(bad[0]+"="+bad[1], func(t *testing.T) {
			t.Setenv(bad[0], bad[1])
			if _, err := LoadController(); err == nil {
				t.Fatalf("want error for %s=%s", bad[0], bad[1])
			}
		})
	}
}

func TestLoadControllerPrewarmFirstIdleWindow(t *testing.T) {
	clearControllerEnv(t)
	c, err := LoadController()
	if err != nil {
		t.Fatalf("LoadController: %v", err)
	}
	if c.PrewarmFirstIdleWindow != 10*time.Minute {
		t.Fatalf("PrewarmFirstIdleWindow = %v, want 10m", c.PrewarmFirstIdleWindow)
	}
	t.Setenv("VKLLM_ONDEMAND_PREWARM_FIRST_IDLE_WINDOW", "45m")
	if c, err := LoadController(); err != nil || c.PrewarmFirstIdleWindow != 45*time.Minute {
		t.Fatalf("LoadController(45m) = %v, %v: the idle-timeout bound is checked at startup only when prewarm is on", c.PrewarmFirstIdleWindow, err)
	}
	t.Setenv("VKLLM_ONDEMAND_PREWARM_FIRST_IDLE_WINDOW", "0s")
	if _, err := LoadController(); err == nil {
		t.Fatal("LoadController: want error for a zero window")
	}
}
