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

const rentalsJSON = `{"rentals":[
 {"gen":12,"startedAt":"2026-11-25T12:54:00Z","origin":"prewarm","outcome":"failed_status","geo":"South Korea, KR","dph":0.637,
  "stages":{"search":0,"create":1,"boot":60}},
 {"gen":11,"startedAt":"2026-11-25T09:37:40Z","readyAt":"2026-11-25T09:44:12Z","outcome":"ready","geo":"Quebec, CA","dph":0.643,
  "stages":{"search":1,"create":1,"boot":105,"link":6,"download":285,"load":9,"ready":296},"downloadMBps":100.3,"tokensPerSecond":41.8}]}`

func TestRentalsGolden(t *testing.T) {
	var doc rentalsDoc
	if err := json.Unmarshal([]byte(rentalsJSON), &doc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	var buf bytes.Buffer
	renderRentals(&buf, doc.Rentals)
	want, err := os.ReadFile(filepath.Join("testdata", "rentals.golden"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if buf.String() != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
}

const rentalProfileJSON = `{"rentals":[
 {"gen":2,"startedAt":"2026-11-25T12:54:00Z","outcome":"ready","geo":"South Korea, KR","dph":0.637,
  "profile":{"slots":2,"contextPerSlot":262144,"estimateMiB":37092},"vramUsedMiB":36800}]}`

const rentalNoProfileJSON = `{"rentals":[
 {"gen":1,"startedAt":"2026-11-25T09:37:40Z","outcome":"ready","geo":"Quebec, CA","dph":0.643}]}`

func TestRentalsProfileAndVRAMColumns(t *testing.T) {
	var withProfile, withoutProfile rentalsDoc
	if err := json.Unmarshal([]byte(rentalProfileJSON), &withProfile); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if err := json.Unmarshal([]byte(rentalNoProfileJSON), &withoutProfile); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	var buf bytes.Buffer
	renderRentals(&buf, withProfile.Rentals)
	out := buf.String()
	if !strings.Contains(out, "PROFILE") || !strings.Contains(out, "VRAM") {
		t.Fatalf("header = %q, want PROFILE and VRAM columns", out)
	}
	if !strings.Contains(out, "2×262144") || !strings.Contains(out, "37092/36800") {
		t.Fatalf("profiled rental = %q", out)
	}

	buf.Reset()
	renderRentals(&buf, withoutProfile.Rentals)
	row := strings.Split(buf.String(), "\n")[1]
	cols := strings.Fields(row)
	// GEN(1) STARTED(2) UTC(1) ORIGIN(1) WHERE(2) $/H(1) -> PROFILE and VRAM are cols[8] and cols[9].
	if cols[8] != "-" || cols[9] != "-" {
		t.Fatalf("no-profile row = %q, want - in PROFILE and VRAM", row)
	}
}

func TestRentalsEmpty(t *testing.T) {
	var buf bytes.Buffer
	renderRentals(&buf, nil)
	if buf.String() != "No rentals recorded yet.\n" {
		t.Fatalf("got %q", buf.String())
	}
}

func TestRenderRentalsShowsBid(t *testing.T) {
	var b strings.Builder
	renderRentals(&b, []rentalDoc{{Gen: 1, StartedAt: time.Unix(0, 0), Outcome: "interrupted", DPH: 0.48, RentalType: "interruptible", BidPrice: 0.44}})
	if !strings.Contains(b.String(), "bid 0.44") || !strings.Contains(b.String(), "interrupted") {
		t.Fatalf("output:\n%s", b.String())
	}
}
