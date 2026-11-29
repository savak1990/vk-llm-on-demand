package offercost

import "testing"

func TestNeedMiB(t *testing.T) { // AC1
	inkling := VRAM{KVBytesPerTokenF16: 32768, PerSlotMiB: 160, OverheadMiB: 1536, MarginMiB: 2048}
	const file = 27_820_099_264
	cases := []struct {
		slots, ctx int
		kv         string
		want       int
	}{
		{4, 262144, "q8_0", 48164},
		{2, 262144, "q8_0", 39140},
		{4, 131072, "q8_0", 39460},
		{1, 4096, "f16", 26532 + 128 + 160 + 1536 + 2048},
		{1, 4096, "q4_0", 26532 + 36 + 160 + 1536 + 2048},
	}
	for _, c := range cases {
		if got := NeedMiB(file, inkling, c.slots, c.ctx, c.kv); got != c.want {
			t.Errorf("NeedMiB(%d x %d %s) = %d, want %d", c.slots, c.ctx, c.kv, got, c.want)
		}
	}
}

func TestNeedMiBUnknownTypeCountsAsF16(t *testing.T) {
	v := VRAM{KVBytesPerTokenF16: 1 << 20}
	if got, want := NeedMiB(0, v, 1, 1, "bogus"), NeedMiB(0, v, 1, 1, "f16"); got != want {
		t.Fatalf("unknown type = %d, want the f16 value %d", got, want)
	}
}
