package provider

import "testing"

func TestMapStatusOutbid(t *testing.T) {
	cases := []struct {
		raw   string
		isBid bool
		want  InstanceStatus
	}{
		{"stopped", true, StatusOutbid},
		{"stopped", false, StatusOther},
		{"loading", true, StatusOther},
		{"running", true, StatusRunning},
		{"exited", true, StatusExited},
	}
	for _, c := range cases {
		if got := MapStatus(c.raw, c.isBid); got != c.want {
			t.Errorf("MapStatus(%q, %v) = %v, want %v", c.raw, c.isBid, got, c.want)
		}
	}
	if !StatusOutbid.Terminal() {
		t.Fatal("StatusOutbid must be terminal")
	}
}
