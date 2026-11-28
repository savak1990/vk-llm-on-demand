package controller

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
)

func TestFakeWorkerKeyAndBuildCreate(t *testing.T) {
	w := newFakeWorker()
	key := w.WorkerKey([]byte("seed"), "iid", 7)
	if key == "" {
		t.Fatal("WorkerKey: empty")
	}
	req := w.BuildCreate(provider.Offer{ID: 11, Hourly: 600000}, store.Profile{Slots: 1}, 60, "vkllm:iid:7", key)
	if req.OfferID != 11 || req.Label != "vkllm:iid:7" || req.DiskGB != 60 {
		t.Fatalf("BuildCreate: %+v", req)
	}
}

func TestFakeWorkerProbeSequenceSticksOnLastValue(t *testing.T) {
	w := newFakeWorker()
	w.SetProbeSequence(ProbeUnreachable, ProbeUnreachable, ProbeLoading, ProbeReady)
	ctx := context.Background()
	want := []ProbeStatus{ProbeUnreachable, ProbeUnreachable, ProbeLoading, ProbeReady, ProbeReady, ProbeReady}
	for i, w0 := range want {
		got, err := w.Probe(ctx, nil, "key", "alias")
		if err != nil {
			t.Fatalf("Probe[%d]: %v", i, err)
		}
		if got != w0 {
			t.Fatalf("Probe[%d] = %v, want %v", i, got, w0)
		}
	}
}

func TestFakeWorkerScrapeNoop(t *testing.T) {
	w := newFakeWorker()
	if _, err := w.Scrape(context.Background(), nil, "k"); err != nil {
		t.Fatalf("Scrape: %v", err)
	}
}

type fakeWorker struct {
	mu            sync.Mutex
	probeSeq      []ProbeStatus
	probeIdx      int
	probeCalls    int
	keyCalls      int
	buildCalls    int
	lastReq       provider.CreateRequest
	progress      DownloadProgress
	progressSeq   []DownloadProgress // if set, each call advances up to the last entry, then repeats it
	progressIdx   int
	progressErr   error
	progressBlock chan struct{} // if set, Progress blocks until this closes or ctx ends
	progressCalls int
	probeKey      string
	scrapeKey     string
	throughput    Throughput
}

func newFakeWorker() *fakeWorker { return &fakeWorker{} }

var _ Worker = (*fakeWorker)(nil)

func (w *fakeWorker) SetProbeSequence(seq ...ProbeStatus) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.probeSeq, w.probeIdx = seq, 0
}

func (w *fakeWorker) WorkerKey(_ []byte, installationID string, gen int64) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.keyCalls++
	return fmt.Sprintf("fake-key-%s-%d", installationID, gen)
}

func (w *fakeWorker) BuildCreate(offer provider.Offer, p store.Profile, diskGB int, label, workerKey string) provider.CreateRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buildCalls++
	w.lastReq = provider.CreateRequest{OfferID: offer.ID, DiskGB: diskGB, Label: label,
		Env: map[string]string{"WORKER_KEY": workerKey, "PARALLEL": strconv.Itoa(p.Slots)}}
	return w.lastReq
}

func (w *fakeWorker) lastCreate() provider.CreateRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastReq
}

func (w *fakeWorker) Probe(_ context.Context, _ http.RoundTripper, key, _ string) (ProbeStatus, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.probeCalls++
	w.probeKey = key
	if len(w.probeSeq) == 0 {
		return ProbeUnreachable, nil
	}
	s := w.probeSeq[w.probeIdx]
	if w.probeIdx < len(w.probeSeq)-1 {
		w.probeIdx++
	}
	return s, nil
}

func (w *fakeWorker) probes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.probeCalls
}

func (w *fakeWorker) Scrape(_ context.Context, _ http.RoundTripper, key string) (Throughput, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.scrapeKey = key
	return w.throughput, nil
}

func (w *fakeWorker) SetProgressSequence(seq ...DownloadProgress) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.progressSeq, w.progressIdx = seq, 0
}

func (w *fakeWorker) Progress(ctx context.Context, _ func(context.Context, string) ([]byte, error)) (DownloadProgress, error) {
	w.mu.Lock()
	w.progressCalls++
	p, err, block := w.progress, w.progressErr, w.progressBlock
	if len(w.progressSeq) > 0 {
		p = w.progressSeq[w.progressIdx]
		if w.progressIdx < len(w.progressSeq)-1 {
			w.progressIdx++
		}
	}
	w.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	if err != nil {
		return DownloadProgress{}, err
	}
	return p, nil
}

func (w *fakeWorker) progressCallCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.progressCalls
}
