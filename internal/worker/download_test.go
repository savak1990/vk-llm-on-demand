package worker

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseProgress(t *testing.T) {
	out := []byte("VKLLM_STAGE start 1000\nVKLLM_STAGE download_begin 2000\nVKLLM_STAGE download_end 9000\nVKLLM_BYTES 12000000000\n")
	p, err := ParseProgress(out)
	if err != nil {
		t.Fatalf("ParseProgress: %v", err)
	}
	if p.Bytes != 12_000_000_000 {
		t.Fatalf("Bytes = %d", p.Bytes)
	}
	if !reflect.DeepEqual(p.Stages, []string{"download_begin", "download_end", "start"}) {
		t.Fatalf("Stages = %q", p.Stages)
	}
}

func TestParseProgressMissingBytes(t *testing.T) {
	for _, out := range []string{"", "VKLLM_BYTES \n", "VKLLM_BYTES x\n"} {
		p, err := ParseProgress([]byte(out))
		if err != nil || p.Bytes != 0 {
			t.Fatalf("%q: Bytes %d err %v, want 0 and nil", out, p.Bytes, err)
		}
	}
}

func TestParseProgressVRAMAndLog(t *testing.T) {
	out := []byte("VKLLM_STAGE server_spawn 1000\n" +
		"VKLLM_STAGE server_healthy 2000\n" +
		"VKLLM_VRAM 45012 49140\n" +
		"VKLLM_BUF 26531.25 8704 1210.5\n" +
		"VKLLM_LOG ggml_backend_cuda_buffer_type_alloc_buffer: allocating 9000.00 MiB on device 0: cudaMalloc failed: out of memory\n" +
		"VKLLM_LOG llama_init_from_model: failed to initialize the context\n" +
		"VKLLM_VRAM\n" +
		"VKLLM_BUF a b c\n" +
		"VKLLM_BYTES 27820099264\n")
	p, err := ParseProgress(out)
	if err != nil {
		t.Fatalf("ParseProgress: %v", err)
	}
	if p.VRAMUsedMiB != 45012 || p.VRAMTotalMiB != 49140 {
		t.Fatalf("vram = %d/%d", p.VRAMUsedMiB, p.VRAMTotalMiB)
	}
	if p.ModelBufMiB != 26532 || p.KVBufMiB != 8704 || p.ComputeBufMiB != 1211 {
		t.Fatalf("buffers = %d %d %d (rounded up)", p.ModelBufMiB, p.KVBufMiB, p.ComputeBufMiB)
	}
	if len(p.LoadLog) != 2 || !strings.Contains(p.LoadLog[0], "out of memory") {
		t.Fatalf("load log = %q", p.LoadLog)
	}
}

func TestParseProgressKeepsTimes(t *testing.T) {
	out := []byte("VKLLM_STAGE download_begin 1764151000000\nVKLLM_STAGE download_end 1764151285500\nVKLLM_BYTES 42\n")
	p, err := ParseProgress(out)
	if err != nil {
		t.Fatalf("ParseProgress: %v", err)
	}
	if got := p.Times["download_end"].Sub(p.Times["download_begin"]); got != 285500*time.Millisecond {
		t.Fatalf("download_end - download_begin = %v, want 285.5s", got)
	}
}
