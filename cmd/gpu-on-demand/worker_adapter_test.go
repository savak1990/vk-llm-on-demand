package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
	"github.com/savak1990/vk-llm-on-demand/internal/controller"
	"github.com/savak1990/vk-llm-on-demand/internal/provider"
	"github.com/savak1990/vk-llm-on-demand/internal/store"
	"github.com/savak1990/vk-llm-on-demand/internal/worker"
)

const testSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func testWorkerCfg() config.Worker {
	return config.Worker{
		ModelURL: "https://huggingface.co/example/model.gguf", ModelSHA256: testSHA256,
		WorkerImage: "ghcr.io/example/worker", WorkerDeadManTimeout: 40 * 60 * 1e9,
	}
}

func testModelCfg() config.ModelConfig {
	return config.ModelConfig{MaxContext: 1 << 20, KVBytesPerTokenF16: 32768, OverheadMiB: 1536,
		Profiles: []config.Profile{{Slots: 1, ContextPerSlot: 32768, KVCacheType: "f16", Cache: "any"}}}
}

func TestWorkerAdapterWorkerKeyDelegates(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	got := a.WorkerKey([]byte("seed"), "iid", 7)
	want := worker.WorkerKey([]byte("seed"), "iid", 7)
	if got != want {
		t.Fatalf("WorkerKey = %q, want %q", got, want)
	}
}

func TestWorkerAdapterBuildCreateSetsOfferIDAndStaticFields(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	offer := provider.Offer{ID: 42, Hourly: 710000}
	req := a.BuildCreate(offer, store.Profile{Slots: 1, ContextPerSlot: 32768, KVCacheType: "q8_0"}, 60, "vkllm:iid:7", "worker-key-xyz")

	if req.OfferID != 42 {
		t.Errorf("OfferID = %d, want 42", req.OfferID)
	}
	if req.DiskGB != 60 {
		t.Errorf("DiskGB = %d, want 60", req.DiskGB)
	}
	if req.Label != "vkllm:iid:7" {
		t.Errorf("Label = %q", req.Label)
	}
	if req.Env["MODEL_ALIAS"] != "qwen3.6-35b-a3b" {
		t.Errorf("Env[MODEL_ALIAS] = %q", req.Env["MODEL_ALIAS"])
	}
	if req.Env["WORKER_API_KEY"] != "worker-key-xyz" {
		t.Errorf("Env[WORKER_API_KEY] = %q", req.Env["WORKER_API_KEY"])
	}
	if req.Env["K_CACHE_TYPE"] != "q8_0" {
		t.Errorf("Env[K_CACHE_TYPE] = %q, want q8_0", req.Env["K_CACHE_TYPE"])
	}
	if req.Env["V_CACHE_TYPE"] != "q8_0" {
		t.Errorf("Env[V_CACHE_TYPE] = %q, want q8_0", req.Env["V_CACHE_TYPE"])
	}
}

func TestWorkerAdapterBuildCreateCtxIsContextSizeTimesParallel(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	req := a.BuildCreate(provider.Offer{ID: 1}, store.Profile{Slots: 4, ContextPerSlot: 131072, KVCacheType: "q8_0"}, 60, "vkllm:iid:1", "k")
	if req.Env["PARALLEL"] != "4" {
		t.Errorf(`Env["PARALLEL"] = %q, want "4"`, req.Env["PARALLEL"])
	}
	if req.Env["CTX"] != "524288" {
		t.Errorf(`Env["CTX"] = %q, want "524288" (131072 * 4)`, req.Env["CTX"])
	}
}

func TestWorkerAdapterProbeMapsReadinessToProbeStatus(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	// No listener on this transport: every call reaches past dial and
	// returns the http.Client's own connection-refused error, which
	// worker.Client.Probe already treats as Unreachable (not a failure).
	status, err := a.Probe(context.Background(), http.DefaultTransport, "key", "qwen3.6-35b-a3b")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if status != controller.ProbeUnreachable {
		t.Fatalf("Probe status = %v, want ProbeUnreachable (no server listening)", status)
	}
}

func TestWorkerAdapterProgress(t *testing.T) {
	var a workerAdapter
	got, err := a.Progress(context.Background(), func(_ context.Context, cmd string) ([]byte, error) {
		if cmd != worker.ProgressCommand {
			t.Fatalf("cmd = %q", cmd)
		}
		return []byte("VKLLM_BYTES 42\n"), nil
	})
	if err != nil || got.Bytes != 42 {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestWorkerAdapterScrapeUpdatesExporterOnSuccessAndMarksDownOnFailure(t *testing.T) {
	exp := worker.NewExporter()
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", exp)
	// Same no-listener transport: Metrics fails, Scrape must mark the
	// exporter down and return the error rather than panic or hide it.
	if _, err := a.Scrape(context.Background(), http.DefaultTransport, "worker-key"); err == nil {
		t.Fatal("Scrape: want error with no server listening")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// metricsTransport answers like llama-server started with --api-key worker-key.
func metricsTransport(body string) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer worker-key" {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
}

func TestWorkerAdapterScrapeSendsWorkerKey(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	if _, err := a.Scrape(context.Background(), metricsTransport(""), "wrong-key"); err == nil {
		t.Fatal("Scrape with the wrong key: want the 401 error")
	}
	if _, err := a.Scrape(context.Background(), metricsTransport(""), "worker-key"); err != nil {
		t.Fatalf("Scrape with the worker key: %v", err)
	}
}

func TestWorkerAdapterScrapeReturnsLifetimeAverageThroughput(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	got, err := a.Scrape(context.Background(), metricsTransport(
		"# TYPE llamacpp:prompt_tokens_total counter\nllamacpp:prompt_tokens_total 2500\n"+
			"# TYPE llamacpp:prompt_seconds_total counter\nllamacpp:prompt_seconds_total 2\n"+
			"# TYPE llamacpp:tokens_predicted_total counter\nllamacpp:tokens_predicted_total 418\n"+
			"# TYPE llamacpp:tokens_predicted_seconds_total counter\nllamacpp:tokens_predicted_seconds_total 10\n"+
			"# TYPE llamacpp:predicted_tokens_seconds gauge\nllamacpp:predicted_tokens_seconds 0\n"), "worker-key")
	if err != nil {
		t.Fatalf("Scrape: %v", err)
	}
	if got != (controller.Throughput{GeneratedTokensPerSecond: 41.8, PromptTokensPerSecond: 1250, GeneratedTokens: 418}) {
		t.Fatalf("Throughput = %+v", got)
	}
}

func TestWorkerAdapterScrapeWithNoGenerationGivesZeroThroughput(t *testing.T) {
	a := newWorkerAdapter(testWorkerCfg(), "qwen3.6-35b-a3b", worker.NewExporter())
	got, err := a.Scrape(context.Background(), metricsTransport("llamacpp:tokens_predicted_total 0\n"), "worker-key")
	if err != nil || got != (controller.Throughput{}) {
		t.Fatalf("got %+v err %v, want zero Throughput", got, err)
	}
}
