package currency

import "testing"

func TestConvertDefaultRates(t *testing.T) {
	table := DefaultTable()
	tests := []struct {
		amount float64
		from   string
		to     string
		want   float64
	}{
		{100, "USD", "USD", 100},
		{100, "usd", "eur", 92},
		{92, "EUR", "USD", 100},
		{100, "USD", "GBP", 79},
		{79, "GBP", "USD", 100},
		{100, "USD", "RUB", 9000},
		{9000, "RUB", "USD", 100},
	}
	for _, tt := range tests {
		got, rate, err := table.Convert(tt.amount, tt.from, tt.to)
		if err != nil {
			t.Fatalf("convert %v %s->%s: %v", tt.amount, tt.from, tt.to, err)
		}
		if got != tt.want {
			t.Fatalf("convert %v %s->%s = %v, want %v (rate %v)", tt.amount, tt.from, tt.to, got, tt.want, rate)
		}
		if tt.from == tt.to && rate != 1 {
			t.Fatalf("same-currency rate = %v", rate)
		}
	}
}

func TestConvertUnsupported(t *testing.T) {
	_, _, err := DefaultTable().Convert(10, "USD", "JPY")
	if err != ErrUnsupportedCurrency {
		t.Fatalf("err = %v", err)
	}
	if DefaultTable().Supported("usd") != true || DefaultTable().Supported("JPY") {
		t.Fatal("Supported mismatch")
	}
}
