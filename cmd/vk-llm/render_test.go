package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Pinned to a non-UTC offset so the goldens only pass if renderStatus
// actually converts to local time, not because local happens to equal UTC.
func TestMain(m *testing.M) {
	time.Local = time.FixedZone("TEST", 3600)
	os.Exit(m.Run())
}

func parseStatusDoc(t *testing.T, jsonStr string) statusDoc {
	var doc statusDoc
	if err := json.Unmarshal([]byte(jsonStr), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestStatusGolden(t *testing.T) {
	cases := []struct {
		name string
		doc  statusDoc
	}{
		{
			"stopped",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "STOPPED",
				"instance": null,
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": false,
				"uptimeSeconds": 0,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": null,
				"cost": {"estimatedInstanceUSD": 0, "estimatedMonthUSD": 0, "budgetMonthUSD": 30},
				"unavailable": ""
			}`),
		},
		{
			"allocating",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "ALLOCATING",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": null
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": false,
				"uptimeSeconds": 0,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": null,
				"cost": {"estimatedInstanceUSD": 0, "estimatedMonthUSD": 0, "budgetMonthUSD": 30},
				"unavailable": ""
			}`),
		},
		{
			"ready",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "READY",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": "2026-11-11T10:30:00Z"
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": true,
				"uptimeSeconds": 1830,
				"lastInferenceFinishedAt": "2026-11-11T10:25:00Z",
				"secondsUntilIdleShutdown": 1800,
				"cost": {"estimatedInstanceUSD": 0.5, "estimatedMonthUSD": 10, "budgetMonthUSD": 30},
				"throughput": {"generatedTokensPerSecond": 41.83, "promptTokensPerSecond": 1250.4},
				"unavailable": ""
			}`),
		},
		{
			"slow",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "READY",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": "2026-11-11T10:30:00Z"
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": true,
				"uptimeSeconds": 1830,
				"lastInferenceFinishedAt": "2026-11-11T10:25:00Z",
				"secondsUntilIdleShutdown": 1800,
				"cost": {"estimatedInstanceUSD": 0.5, "estimatedMonthUSD": 10, "budgetMonthUSD": 30},
				"throughput": {"generatedTokensPerSecond": 8.04, "promptTokensPerSecond": 1530},
				"slowHost": {"tokensPerSecond": 8.0, "floor": 20},
				"unavailable": ""
			}`),
		},
		{
			"draining",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "DRAINING",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": "2026-11-11T10:30:00Z"
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": true,
				"uptimeSeconds": 1830,
				"lastInferenceFinishedAt": "2026-11-11T10:25:00Z",
				"secondsUntilIdleShutdown": 0,
				"cost": {"estimatedInstanceUSD": 0.5, "estimatedMonthUSD": 10, "budgetMonthUSD": 30},
				"unavailable": ""
			}`),
		},
		{
			"unavailable",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "STOPPED",
				"instance": null,
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": false,
				"uptimeSeconds": 0,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": null,
				"cost": {"estimatedInstanceUSD": 0, "estimatedMonthUSD": 0, "budgetMonthUSD": 30},
				"unavailable": "no_offer"
			}`),
		},
		{
			"desired_match",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "READY",
				"desired": "RUNNING",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": "2026-11-11T10:30:00Z"
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": true,
				"uptimeSeconds": 1830,
				"lastInferenceFinishedAt": "2026-11-11T10:25:00Z",
				"secondsUntilIdleShutdown": 1800,
				"cost": {"estimatedInstanceUSD": 0.5, "estimatedMonthUSD": 10, "budgetMonthUSD": 30},
				"unavailable": ""
			}`),
		},
		{
			"ready_cost",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "READY",
				"instance": {
					"gpu": "RTX 6000Ada", "machineId": 40508, "priceUSDPerHour": 0.6156,
					"createdAt": "2026-11-22T10:30:00Z", "readyAt": "2026-11-22T10:40:00Z",
					"prices": {"gpuUSDPerHour": 0.56, "storageUSDPerGBMonth": 0.667, "downloadUSDPerGB": 0.039, "uploadUSDPerGB": 0.039},
					"inetDownMbps": 889.4
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": true,
				"uptimeSeconds": 1530,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": 1800,
				"cost": {
					"estimatedInstanceUSD": 1.41, "estimatedMonthUSD": 4.2, "budgetMonthUSD": 30,
					"breakdown": {"gpuUSD": 0.24, "storageUSD": 0.03, "downloadUSD": 1.14},
					"selection": {"modelBytes": 29200000000, "horizonSeconds": 1800, "estimatedDownloadSeconds": 263, "estimatedDownloadUSD": 1.14, "estimatedSessionUSD": 1.49}
				},
				"unavailable": ""
			}`),
		},
		{
			"cache",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "STOPPED",
				"instance": null,
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": false,
				"uptimeSeconds": 0,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": null,
				"cost": {"estimatedInstanceUSD": 0, "estimatedMonthUSD": 0, "budgetMonthUSD": 30},
				"unavailable": "",
				"cacheVolumes": [{"machineId": 40508, "state": "ready", "expiresAt": "2026-11-29T10:00:00Z"}]
			}`),
		},
		{
			"desired_mismatch",
			parseStatusDoc(t, `{
				"provider": "vast.ai",
				"state": "ALLOCATING",
				"desired": "STOPPED",
				"instance": {
					"gpu": "RTX 4090",
					"machineId": 12345,
					"priceUSDPerHour": 0.71,
					"createdAt": "2026-11-11T10:30:00Z",
					"readyAt": null
				},
				"model": {"alias": "qwen-35b", "contextSize": 32768},
				"ready": false,
				"uptimeSeconds": 0,
				"lastInferenceFinishedAt": null,
				"secondsUntilIdleShutdown": null,
				"cost": {"estimatedInstanceUSD": 0, "estimatedMonthUSD": 0, "budgetMonthUSD": 30},
				"unavailable": ""
			}`),
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			renderStatus(&buf, c.doc)
			want, err := os.ReadFile(filepath.Join("testdata", "status_"+c.name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			if buf.String() != string(want) {
				t.Errorf("render mismatch:\ngot:\n%s\nwant:\n%s", buf.String(), string(want))
			}
		})
	}
}

func TestRenderStatusProfile(t *testing.T) {
	var doc statusDoc
	if err := json.Unmarshal([]byte(`{"state":"READY","instance":{"gpu":"RTX PRO 5000"},"model":{"alias":"inkling-2-mini","contextSize":262144,"profile":{"slots":4,"contextPerSlot":262144,"kvCacheType":"q8_0","gpuRamMiB":73415}}}`), &doc); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	renderStatus(&b, doc)
	out := b.String()
	if !strings.Contains(out, "RTX PRO 5000 (72 GB)") || !strings.Contains(out, "profile 4 × 262144 q8_0") {
		t.Fatalf("status output:\n%s", out)
	}
}

func TestJSONRender(t *testing.T) {
	raw := []byte(`{"state":"READY","ready":true}`)
	var buf bytes.Buffer
	renderJSON(&buf, raw)
	if buf.String() != string(raw) {
		t.Errorf("JSON render mismatch:\ngot:\n%s\nwant:\n%s", buf.String(), string(raw))
	}
}

func TestDownloadLineUsesSelectionNotBreakdown(t *testing.T) {
	// Before the ledger entry opens, breakdown.downloadUSD is 0; the line shows the amount charged at create.
	doc := parseStatusDoc(t, `{"state": "READY",
		"instance": {"priceUSDPerHour": 0.6156, "prices": {"gpuUSDPerHour": 0.56, "downloadUSDPerGB": 0.039}},
		"cost": {"breakdown": {"downloadUSD": 0},
			"selection": {"modelBytes": 29200000000, "estimatedDownloadSeconds": 263, "estimatedDownloadUSD": 1.14}}}`)
	var buf bytes.Buffer
	renderStatus(&buf, doc)
	if !strings.Contains(buf.String(), "$1.14 (29.2 GB") {
		t.Fatalf("Download line does not show the selection amount:\n%s", buf.String())
	}
}
