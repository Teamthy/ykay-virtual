package payment_provider

import "testing"

func TestToMinorUnits(t *testing.T) {
	cases := []struct {
		amount float64
		want   int64
	}{
		{8192.22, 819222}, // int64(8192.22*100) == 819221 (the H3 bug)
		{0.29, 29},        // int64(0.29*100) == 28
		{1.15, 115},       // int64(1.15*100) == 114
		{19.99, 1999},     // int64(19.99*100) == 1998
		{0, 0},
		{0.01, 1},
		{1, 100},
		{15000, 1500000},
		{4.35, 435},
		{1234567.89, 123456789},
		{-8192.22, -819222},
	}
	for _, c := range cases {
		if got := ToMinorUnits(c.amount); got != c.want {
			t.Errorf("ToMinorUnits(%v) = %d, want %d", c.amount, got, c.want)
		}
	}
}

func TestMinorUnitsRoundTrip(t *testing.T) {
	// Every kobo value up to ₦20,000 must survive kobo → naira → kobo.
	for k := int64(0); k <= 2_000_000; k++ {
		if got := ToMinorUnits(FromMinorUnits(k)); got != k {
			t.Fatalf("round trip %d → %d", k, got)
		}
	}
}

func TestSameAmount(t *testing.T) {
	if !SameAmount(8192.22, 819222.0/100) {
		t.Error("8192.22 must equal 819222 kobo")
	}
	if SameAmount(8192.22, 8192.21) {
		t.Error("a one-kobo difference must not reconcile")
	}
	if SameAmount(100.00, 100.004) != true {
		t.Error("sub-kobo float noise must reconcile")
	}
}
