package offercost

const mib = 1 << 20

// VRAM holds a model's measured VRAM constants.
type VRAM struct {
	KVBytesPerTokenF16 int64
	PerSlotMiB         int
	OverheadMiB        int
	MarginMiB          int
}

// kvFactor is each KV cache type's llama.cpp block size over f16 (bytes per 32 values).
var kvFactor = map[string][2]int64{"f16": {1, 1}, "q8_0": {34, 64}, "q4_0": {18, 64}}

// NeedMiB is the VRAM a profile needs; an unknown KV type counts as f16, the largest.
func NeedMiB(fileBytes int64, v VRAM, slots, contextPerSlot int, kvType string) int {
	f, ok := kvFactor[kvType]
	if !ok {
		f = kvFactor["f16"]
	}
	kv := v.KVBytesPerTokenF16 * f[0] * int64(contextPerSlot) * int64(slots)
	return int(ceilDiv(fileBytes, mib)+ceilDiv(kv, f[1]*mib)) + v.PerSlotMiB*slots + v.OverheadMiB + v.MarginMiB
}

func ceilDiv(a, b int64) int64 { return (a + b - 1) / b }
