package mileagelog

import (
	"errors"
	"testing"
)

func TestParseMiles(t *testing.T) {
	for in, want := range map[string]int64{"12": 1200, "12.5": 1250, "12.05": 1205, " 0.01 ": 1, "999999.99": 99999999} {
		got, err := parseMiles(in)
		if err != nil || got != want {
			t.Errorf("parseMiles(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "0.00", "-3", "1.234", "1,000", "abc", "1e3", "1234567", ".5"} {
		if _, err := parseMiles(in); err == nil {
			t.Errorf("parseMiles(%q) passed", in)
		}
	}
}

func TestParseRate(t *testing.T) {
	for in, want := range map[string]int64{"0.7": 700, "$0.725": 725, "1": 1000, "0.65": 650, " 2.000 ": 2000} {
		got, err := parseRate(in)
		if err != nil || got != want {
			t.Errorf("parseRate(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := parseRate("  "); !errors.Is(err, errNoRate) {
		t.Errorf("a blank rate: %v", err)
	}
	for _, in := range []string{"0", "0.000", "abc", "0.7255", "-1", "70 cents", "12345"} {
		if _, err := parseRate(in); !errors.Is(err, errBadRate) {
			t.Errorf("parseRate(%q): %v, want errBadRate", in, err)
		}
	}
}

func TestCostCents(t *testing.T) {
	for _, c := range []struct {
		miles, rate, want int64
	}{
		{1250, 700, 875},                  // 12.5 mi at $0.700 = $8.75
		{1000, 725, 725},                  // 10 mi at $0.725 = $7.25
		{1, 725, 1},                       // 0.01 mi at $0.725 = 0.725 cents, rounds up to 1
		{1, 499, 0},                       // 0.499 cents rounds down
		{1, 500, 1},                       // half a cent rounds up
		{333, 655, 218},                   // 3.33 mi at $0.655 = $2.18115
		{99999999, 9999999, 999999890000}, // the largest inputs fit in int64
	} {
		if got := costCents(c.miles, c.rate); got != c.want {
			t.Errorf("costCents(%d, %d) = %d, want %d", c.miles, c.rate, got, c.want)
		}
	}
}

func TestText(t *testing.T) {
	if dollars(123456789) != "$1,234,567.89" || dollars(5) != "$0.05" || dollars(100) != "$1.00" {
		t.Errorf("dollars: %s %s %s", dollars(123456789), dollars(5), dollars(100))
	}
	if milesText(1250) != "12.5" || milesText(1200) != "12" || milesText(1205) != "12.05" {
		t.Errorf("miles: %s %s %s", milesText(1250), milesText(1200), milesText(1205))
	}
	if rateText(700) != "$0.700" || rateText(1725) != "$1.725" {
		t.Errorf("rate: %s %s", rateText(700), rateText(1725))
	}
}
