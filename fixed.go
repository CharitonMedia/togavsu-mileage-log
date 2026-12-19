package mileagelog

// Fixed numbers, spelled as arithmetic: the convention of the core's example module
// matter-clock and of Documents, so the core's settings source check
// (modulekit.CheckSource, AC-030) can tell a fixed rule from a tunable. Each one is a
// rule of a unit or format the module reads or writes. The mileage rate and anything else
// a firm might change is a module setting in package/togavsu-module.yaml, never one of
// these.
var (
	zero  = int(0)
	one   = zero + 1
	two   = one + one
	three = two + one
	five  = two + three
	ten   = two * five
)

var (
	// hundredths: miles are kept in hundredths of a mile, two decimal places.
	hundredths = int64(ten * ten)
	// mills: the rate is kept in mills, a thousandth of a dollar, three decimal places.
	mills = int64(ten * ten * ten)
	// centsPerDollar: a dollar is a hundred cents.
	centsPerDollar = int64(ten * ten)
	// milesDecimals and rateDecimals are how many decimal places each value may have.
	milesDecimals = two
	rateDecimals  = three
	// firstGroup is the first group of a regexp match.
	firstGroup = one
	// formBytes is the most a form or JSON body may hold: one trip is a few lines of text.
	formBytes = int64(one << (ten * two))
	// textMax is the longest place name or purpose a trip keeps, in characters.
	textMax = five * ten * ten
	// tripRows is how many trips the page shows, newest first.
	tripRows = two * ten * ten
	// nanosPerSecond: a second is a thousand million nanoseconds, a time.Duration's unit.
	nanosPerSecond = mills * mills * mills
	// idemKeyChars is the longest Idempotency-Key the core takes.
	idemKeyChars = two * ten * ten
)
