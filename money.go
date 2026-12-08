package mileagelog

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// Miles and the rate are read as exact decimals and kept as whole numbers: miles in
// hundredths of a mile and the rate in mills (thousandths of a dollar). No float ever
// touches money. The amount is miles times rate, rounded half up to the cent.

var (
	// A number of miles: up to six whole digits and up to two decimals ("12", "12.5").
	milesRe = regexp.MustCompile(`^([0-9]{1,6})(?:\.([0-9]{1,2}))?$`)
	// A rate in dollars: up to four whole digits and up to three decimals, with an
	// optional leading dollar sign ("0.7", "$0.725").
	rateRe = regexp.MustCompile(`^\$?([0-9]{1,4})(?:\.([0-9]{1,3}))?$`)
)

// errNoRate means the firm has not set a mileage rate.
var errNoRate = errors.New("no mileage rate is set")

// errBadRate means the firm's rate setting is not a dollar amount the module can read.
var errBadRate = errors.New("the mileage rate setting is not a dollar amount")

// fixedPoint reads whole and frac (frac has at most places digits) as an integer in
// units of 10^-places.
func fixedPoint(whole, frac string, places int, unit int64) (int64, error) {
	w, err := strconv.ParseInt(whole, ten, int(int64Bits))
	if err != nil {
		return zero64, err
	}
	for len(frac) < places {
		frac += "0"
	}
	var f int64
	if frac != "" {
		if f, err = strconv.ParseInt(frac, ten, int(int64Bits)); err != nil {
			return zero64, err
		}
	}
	return w*unit + f, nil
}

// parseMiles reads miles as typed and returns hundredths of a mile, more than zero.
func parseMiles(s string) (int64, error) {
	m := milesRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return zero64, errors.New("miles must be a number with at most two decimal places, such as 12 or 12.5")
	}
	v, err := fixedPoint(m[firstGroup], m[firstGroup+one], milesDecimals, hundredths)
	if err != nil || v <= zero64 {
		return zero64, errors.New("miles must be more than zero")
	}
	return v, nil
}

// parseRate reads the firm's rate setting and returns mills per mile. A blank setting
// is errNoRate; anything else that isn't a dollar amount above zero is errBadRate.
func parseRate(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return zero64, errNoRate
	}
	m := rateRe.FindStringSubmatch(s)
	if m == nil {
		return zero64, errBadRate
	}
	v, err := fixedPoint(m[firstGroup], m[firstGroup+one], rateDecimals, mills)
	if err != nil || v <= zero64 {
		return zero64, errBadRate
	}
	return v, nil
}

// costCents is miles (hundredths) times rate (mills), rounded half up to the cent.
// hundredths of a mile times mills is a hundred-thousandth of a dollar, so the cents are
// the product over a thousand.
func costCents(milesHundredths, rateMills int64) int64 {
	unit := hundredths * mills / centsPerDollar
	return (milesHundredths*rateMills + unit/int64(two)) / unit
}

// dollars writes cents as $1,234.56.
func dollars(cents int64) string {
	neg := cents < zero64
	if neg {
		cents = -cents
	}
	whole := strconv.FormatInt(cents/centsPerDollar, ten)
	frac := strconv.FormatInt(cents%centsPerDollar+centsPerDollar, ten)[one:]
	var b strings.Builder
	for i, r := range whole {
		if i > zero && (len(whole)-i)%three == zero {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := "$" + b.String() + "." + frac
	if neg {
		return "-" + out
	}
	return out
}

// decimal writes v, in units of 10^-places, with exactly places decimals ("0.700").
func decimal(v int64, places int, unit int64) string {
	frac := strconv.FormatInt(v%unit+unit, ten)[one:]
	return strconv.FormatInt(v/unit, ten) + "." + frac[:places]
}

// milesText writes hundredths of a mile without trailing zeros ("12.5", "12").
func milesText(h int64) string {
	s := strings.TrimRight(decimal(h, milesDecimals, hundredths), "0")
	return strings.TrimSuffix(s, ".")
}

// rateText writes mills as dollars with three decimals ("$0.700").
func rateText(m int64) string { return "$" + decimal(m, rateDecimals, mills) }

var (
	zero64    = int64(zero)
	int64Bits = int64(ten*five + ten + two + two)
)
