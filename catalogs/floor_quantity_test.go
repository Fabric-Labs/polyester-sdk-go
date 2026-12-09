package catalogs_test

import (
	stderrors "errors"
	"math"
	"math/big"
	"math/rand"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// floorPair is a spot pair row as the catalog publishes it.
func floorPair(symbol string, symbolID uint32, scale int, step any) map[string]any {
	pair := map[string]any{
		"symbol":              symbol,
		"symbol_id":           float64(symbolID),
		"base_quantity_scale": float64(scale),
	}
	if step != nil {
		pair["step_size"] = step
	}
	return pair
}

var dogePair = floorPair("DOGE-USDT", 7, 8, "0.000001")

// hydrated loads pairs the way the client does, validating them.
func hydrated(t *testing.T, pairs ...map[string]any) *catalogs.Manager {
	t.Helper()
	rows := make([]any, len(pairs))
	for i, pair := range pairs {
		rows[i] = pair
	}
	m := catalogs.NewManager()
	if err := m.HydrateSpotConfig(map[string]any{"pairs": rows}); err != nil {
		t.Fatal(err)
	}
	return m
}

// raw sets SpotConfig directly, which a caller can do without hydrating, so
// a row the hydration check would refuse still reaches the helper.
func raw(pairs ...map[string]any) *catalogs.Manager {
	rows := make([]any, len(pairs))
	for i, pair := range pairs {
		rows[i] = pair
	}
	m := catalogs.NewManager()
	m.SpotConfig = map[string]any{"pairs": rows}
	return m
}

func floorOK(t *testing.T, m *catalogs.Manager, symbol string, qty models.QtyInput) models.QtyScaled {
	t.Helper()
	out, err := m.FloorQuantityForSymbol(symbol, qty)
	if err != nil {
		t.Fatalf("FloorQuantityForSymbol(%q): %v", symbol, err)
	}
	return out
}

// refusal floors qty and returns the uncoded validation error it must fail with.
func refusal(t *testing.T, m *catalogs.Manager, symbol string, qty models.QtyInput) string {
	t.Helper()
	out, err := m.FloorQuantityForSymbol(symbol, qty)
	if err == nil {
		t.Fatalf("FloorQuantityForSymbol(%q) = %d, want an error", symbol, out.Scaled())
	}
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) {
		t.Fatalf("error %T %v, want *errors.ValidationError", err, err)
	}
	if validation.Code != "" || len(validation.Violations) != 0 || len(validation.Metadata) != 0 {
		t.Fatalf("error %+v carries a code, violations or metadata; want a plain SDK refusal", validation)
	}
	if out != (models.QtyScaled{}) {
		t.Fatalf("a refusal returned %+v, want the zero QtyScaled", out)
	}
	return validation.Msg
}

func wantContains(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(msg, part) {
			t.Fatalf("error %q does not contain %q", msg, part)
		}
	}
}

func wantFormat(t *testing.T, q models.QtyScaled, want string) {
	t.Helper()
	got, err := q.Format()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Format() = %q, want %q", got, want)
	}
}

func TestFloorQuantityDOGEFloorsToTheStepFinerThanTheScaleAllows(t *testing.T) {
	out := floorOK(t, hydrated(t, dogePair), "DOGE-USDT", models.QtyFromDecimal("123.45678912"))

	if out.Scaled() != 12_345_678_900 {
		t.Fatalf("Scaled() = %d, want 12345678900", out.Scaled())
	}
	if scale := out.Scale(); scale == nil || *scale != 8 {
		t.Fatalf("Scale() = %v, want 8", scale)
	}
	if out.Domain() != models.QuantityDomainOrderBase || out.Symbol() != "DOGE-USDT" {
		t.Fatalf("domain=%q symbol=%q, want order_base DOGE-USDT", out.Domain(), out.Symbol())
	}
	if id := out.SymbolID(); id == nil || *id != 7 {
		t.Fatalf("SymbolID() = %v, want 7", id)
	}
	wantFormat(t, out, "123.456789")
}

func TestFloorQuantityReadsAScaledQuantityLikeADecimal(t *testing.T) {
	m := hydrated(t, dogePair)
	for name, qty := range map[string]models.QtyScaled{
		// A fill's CumQty: bound to the pair at its scale.
		"bound": models.MustQtyScaled(12_345_678_912).WithScale(8).WithSymbol("DOGE-USDT").WithSymbolID(7),
		// No scale: in the pair's units, as Orders.Create reads it.
		"unscaled": models.MustQtyScaled(12_345_678_912),
		// Another scale: read at its own scale.
		"finer":   models.MustQtyScaled(1_234_567_891_299).WithScale(10),
		"coarser": models.MustQtyScaled(1_234_567).WithScale(4),
	} {
		out := floorOK(t, m, "DOGE-USDT", models.QtyFromScaled(qty))
		want := int64(12_345_678_900)
		if name == "coarser" {
			want = 12_345_670_000
		}
		if out.Scaled() != want {
			t.Fatalf("%s: Scaled() = %d, want %d", name, out.Scaled(), want)
		}
	}
}

func TestFloorQuantityDropsDigitsPastTheScaleRatherThanRefusingThem(t *testing.T) {
	m := hydrated(t, dogePair)
	out := floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal("123.456789129999999999999999999999"))
	wantFormat(t, out, "123.456789")
	// Surrounding spaces are read as the order calls read them.
	out = floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal(" 1.5\n"))
	wantFormat(t, out, "1.5")
}

func TestFloorQuantityScaleZeroIsValid(t *testing.T) {
	m := hydrated(t, floorPair("WHOLE-USDT", 3, 0, "1"))

	if out := floorOK(t, m, "WHOLE-USDT", models.QtyFromDecimal("41.999")); out.Scaled() != 41 {
		t.Fatalf("Scaled() = %d, want 41", out.Scaled())
	}
	out := floorOK(t, m, "WHOLE-USDT", models.QtyFromDecimal("7"))
	if scale := out.Scale(); out.Scaled() != 7 || scale == nil || *scale != 0 {
		t.Fatalf("got %d at scale %v, want 7 at scale 0", out.Scaled(), scale)
	}
	// A step of several whole units at scale 0.
	m = hydrated(t, floorPair("LOT-USDT", 4, 0, "10"))
	wantFormat(t, floorOK(t, m, "LOT-USDT", models.QtyFromDecimal("129.9")), "120")
}

func TestFloorQuantityAStepCoarserThanTheScaleUnit(t *testing.T) {
	m := hydrated(t, floorPair("BTC-USDT", 1, 8, "0.001"))
	out := floorOK(t, m, "BTC-USDT", models.QtyFromDecimal("0.12345678"))
	if out.Scaled() != 12_300_000 {
		t.Fatalf("Scaled() = %d, want 12300000", out.Scaled())
	}
	wantFormat(t, out, "0.123")

	whole := hydrated(t, floorPair("ETH-USDT", 2, 4, "5"))
	wantFormat(t, floorOK(t, whole, "ETH-USDT", models.QtyFromDecimal("14.9999")), "10")
}

func TestFloorQuantityAStepEqualToTheScaleUnitOnlyTruncatesToTheScale(t *testing.T) {
	m := hydrated(t, floorPair("BTC-USDT", 1, 8, "0.00000001"))
	if out := floorOK(t, m, "BTC-USDT", models.QtyFromDecimal("0.123456789")); out.Scaled() != 12_345_678 {
		t.Fatalf("Scaled() = %d, want 12345678", out.Scaled())
	}
}

func TestFloorQuantityAStepThatIsNotAPowerOfTen(t *testing.T) {
	m := hydrated(t,
		floorPair("FIVE-USDT", 1, 8, "0.000005"),
		floorPair("QUARTER-USDT", 2, 2, "0.25"),
	)
	for _, tc := range []struct{ symbol, in, want string }{
		{"FIVE-USDT", "1.23456789", "1.234565"},
		{"FIVE-USDT", "0.0000099", "0.000005"},
		{"FIVE-USDT", "0.00001", "0.00001"},
		{"QUARTER-USDT", "3.99", "3.75"},
		{"QUARTER-USDT", "3.749", "3.5"},
		{"QUARTER-USDT", "0.25", "0.25"},
		{"QUARTER-USDT", "10", "10"},
	} {
		wantFormat(t, floorOK(t, m, tc.symbol, models.QtyFromDecimal(tc.in)), tc.want)
	}
}

func TestFloorQuantityAValueAlreadyOnTheGridComesBackUnchanged(t *testing.T) {
	m := hydrated(t, dogePair, floorPair("BTC-USDT", 1, 8, "0.001"))
	for _, tc := range []struct{ symbol, value string }{
		{"DOGE-USDT", "123.456789"},
		{"BTC-USDT", "2.5"},
		{"BTC-USDT", "0.001"},
	} {
		wantFormat(t, floorOK(t, m, tc.symbol, models.QtyFromDecimal(tc.value)), tc.value)
	}
	// Trailing zeros past the scale are the same value.
	if out := floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal("1.0000000000000")); out.Scaled() != 100_000_000 {
		t.Fatalf("Scaled() = %d, want 100000000", out.Scaled())
	}
	// A scaled quantity on the grid comes back with the same units.
	on := models.MustQtyScaled(12_345_678_900).WithScale(8)
	if out := floorOK(t, m, "DOGE-USDT", models.QtyFromScaled(on)); out.Scaled() != on.Scaled() {
		t.Fatalf("Scaled() = %d, want %d", out.Scaled(), on.Scaled())
	}
}

func TestFloorQuantityReadsCamelCaseKeysAndAStepWithTrailingZeros(t *testing.T) {
	m := catalogs.NewManager()
	m.SpotConfig = map[string]any{"pairs": []any{map[string]any{
		"symbol": "DOGE-USDT", "symbolId": float64(7), "baseQuantityScale": float64(8), "stepSize": "0.0000010",
	}}}
	out := floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal("1.0000019"))
	if id := out.SymbolID(); out.Scaled() != 100_000_100 || id == nil || *id != 7 {
		t.Fatalf("got %d for symbol_id %v, want 100000100 for 7", out.Scaled(), id)
	}
}

func TestFloorQuantityTheLargestInt64QuantityFloors(t *testing.T) {
	m := hydrated(t, floorPair("BIG-USDT", 9, 8, "0.00000001"))
	if out := floorOK(t, m, "BIG-USDT", models.QtyFromDecimal("92233720368.54775807")); out.Scaled() != math.MaxInt64 {
		t.Fatalf("Scaled() = %d, want MaxInt64", out.Scaled())
	}
	max := models.MustQtyScaled(math.MaxInt64)
	if out := floorOK(t, m, "BIG-USDT", models.QtyFromScaled(max)); out.Scaled() != math.MaxInt64 {
		t.Fatalf("Scaled() = %d, want MaxInt64", out.Scaled())
	}
}

// orderRequest is a DOGE-USDT market sell of qty.
func orderRequest(qty models.QtyInput) models.CreateOrderRequest {
	symbol := "DOGE-USDT"
	symbolID := uint32(7)
	return models.CreateOrderRequest{Symbol: &symbol, SymbolID: &symbolID, Side: "sell", OrderType: "market", Qty: qty}
}

func TestFloorQuantityAnOrderTakesTheResultAsIsAndAnotherPairRefusesIt(t *testing.T) {
	m := hydrated(t, dogePair, floorPair("BTC-USDT", 1, 8, "0.001"))
	qty := floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal("123.45678912"))

	proto, err := codecs.CreateOrderToProto(orderRequest(models.QtyFromScaled(qty)), 8, -1)
	if err != nil {
		t.Fatal(err)
	}
	if got := proto.GetOrder().GetBaseQtyScaled(); got != 12_345_678_900 {
		t.Fatalf("base_qty_scaled = %d, want 12345678900", got)
	}

	btc := "BTC-USDT"
	btcID := uint32(1)
	req := orderRequest(models.QtyFromScaled(qty))
	req.Symbol, req.SymbolID = &btc, &btcID
	if _, err := codecs.CreateOrderToProto(req, 8, -1); err == nil || !strings.Contains(err.Error(), "symbol mismatch") {
		t.Fatalf("a BTC-USDT order took a DOGE-USDT quantity: err=%v", err)
	}
	// Flooring is for one pair: its result is refused when floored for another.
	wantContains(t, refusal(t, m, "BTC-USDT", models.QtyFromScaled(qty)), "qty", "symbol mismatch")
}

func TestFloorQuantityLeavesOrderEncodingUnroundedAndTheCatalogUnchanged(t *testing.T) {
	m := hydrated(t, dogePair)

	// More decimals than the scale: still refused before sending.
	if _, err := codecs.CreateOrderToProto(orderRequest(models.QtyFromDecimal("0.1234567")), 6, -1); err == nil ||
		!strings.Contains(err.Error(), "6 decimal places") {
		t.Fatalf("an order rounded a quantity past its scale: err=%v", err)
	}
	// Off the step but within the scale: sent as given, for the server to refuse.
	proto, err := codecs.CreateOrderToProto(orderRequest(models.QtyFromDecimal("123.45678912")), 8, -1)
	if err != nil {
		t.Fatal(err)
	}
	if got := proto.GetOrder().GetBaseQtyScaled(); got != 12_345_678_912 {
		t.Fatalf("base_qty_scaled = %d, want the unrounded 12345678912", got)
	}
	floorOK(t, m, "DOGE-USDT", models.QtyFromDecimal("123.45678912"))
	if pairs, _ := m.SpotConfig["pairs"].([]any); len(pairs) != 1 || pairs[0].(map[string]any)["step_size"] != "0.000001" {
		t.Fatalf("flooring changed the catalog: %v", m.SpotConfig)
	}
}

func TestFloorQuantityAQuantityOfAnotherPairOrDomainIsRefused(t *testing.T) {
	m := hydrated(t, dogePair, floorPair("BTC-USDT", 1, 8, "0.001"))

	btc := models.MustQtyScaled(100_000_000).WithScale(8).WithSymbol("BTC-USDT").WithSymbolID(1)
	wantContains(t, refusal(t, m, "DOGE-USDT", models.QtyFromScaled(btc)), "qty", "symbol mismatch")

	otherID := models.MustQtyScaled(100_000_000).WithScale(8).WithSymbolID(1)
	wantContains(t, refusal(t, m, "DOGE-USDT", models.QtyFromScaled(otherID)), "qty", "symbol_id mismatch")

	quote := models.QtyFromQuoteScaled(1_000_000, 6)
	wantContains(t, refusal(t, m, "DOGE-USDT", quote), "qty", "domain mismatch")
}

func TestFloorQuantityAResultOfZeroIsRefused(t *testing.T) {
	m := hydrated(t, dogePair)
	for _, tc := range []struct {
		qty  models.QtyInput
		want string
	}{
		{models.QtyFromDecimal("0.00000099"), "qty 0.00000099 floors to zero on DOGE-USDT's step_size 0.000001"},
		{models.QtyFromDecimal("0.000000009"), "qty 0.000000009 floors to zero on DOGE-USDT's step_size 0.000001"},
		{models.QtyFromDecimal("0"), "qty 0 floors to zero on DOGE-USDT's step_size 0.000001"},
		{models.QtyFromDecimal("-0"), "qty 0 floors to zero on DOGE-USDT's step_size 0.000001"},
		{models.QtyFromDecimal("0.000"), "qty 0.000 floors to zero"},
		{models.QtyFromDecimal("0." + strings.Repeat("0", 5000) + "1"), "floors to zero on DOGE-USDT's step_size 0.000001"},
		{models.QtyFromScaled(models.MustQtyScaled(99).WithScale(8)), "qty 0.00000099 floors to zero"},
		{models.QtyFromScaled(models.MustQtyScaled(0)), "qty 0 floors to zero"},
	} {
		msg := refusal(t, m, "DOGE-USDT", tc.qty)
		wantContains(t, msg, tc.want)
		if len(msg) > 200 {
			t.Fatalf("error is %d characters; a long qty must be shortened in it", len(msg))
		}
	}
}

func TestFloorQuantityAnInvalidInputIsRefused(t *testing.T) {
	m := hydrated(t, dogePair)
	for _, tc := range []struct {
		qty  models.QtyInput
		want string
	}{
		{models.QtyFromDecimal("-1"), "qty must be non-negative"},
		{models.QtyFromDecimal("-0.000001"), "qty must be non-negative"},
		{models.QtyFromDecimal("1e3"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("1_000"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal(""), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("1."), "qty must be a valid decimal string"},
		{models.QtyFromDecimal(".5"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("+1"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("NaN"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("١"), "qty must be a valid decimal string"},
		{models.QtyFromDecimal("1/2"), "qty must be a valid decimal string"},
		{models.QtyInput{}, "qty is required"},
		{models.QtyFromDecimal("92233720368.54775808"), "qty exceeds int64 range"},
		{models.QtyFromDecimal(strings.Repeat("9", 5000)), "qty exceeds int64 range"},
		{models.QtyFromDecimal("100000000000"), "qty exceeds int64 range"},
		// MaxInt64 at scale 0 is past the int64 range at the pair's scale 8.
		{models.QtyFromScaled(models.MustQtyScaled(math.MaxInt64).WithScale(0)), "qty exceeds int64 range"},
		{models.QtyFromScaled(models.MustQtyScaled(1).WithScale(-1)), "qty.scale"},
		{models.QtyFromScaled(models.MustQtyScaled(1).WithScale(37)), "qty.scale"},
	} {
		wantContains(t, refusal(t, m, "DOGE-USDT", tc.qty), tc.want)
	}
}

func TestFloorQuantityAnUnknownSymbolIsRefused(t *testing.T) {
	msg := refusal(t, hydrated(t, dogePair), "SHIB-USDT", models.QtyFromDecimal("1"))
	wantContains(t, msg, `symbol "SHIB-USDT" is not in the loaded spot catalog`)
	wantContains(t, refusal(t, hydrated(t, dogePair), "", models.QtyFromDecimal("1")), "symbol")
}

func TestFloorQuantityNoLoadedCatalogIsRefused(t *testing.T) {
	msg := refusal(t, catalogs.NewManager(), "DOGE-USDT", models.QtyFromDecimal("1"))
	wantContains(t, msg, "spot catalog is not loaded", "WaitForCatalogs")

	var zero catalogs.Manager
	wantContains(t, refusal(t, &zero, "DOGE-USDT", models.QtyFromDecimal("1")), "spot catalog is not loaded")
}

func TestFloorQuantityAFailedLoadIsRefusedWithItsReason(t *testing.T) {
	m := catalogs.NewManager()
	finish := m.BeginHydration()
	finish(stderrors.New("spot catalog response is not an object"))

	msg := refusal(t, m, "DOGE-USDT", models.QtyFromDecimal("1"))
	wantContains(t, msg, "spot catalog is not loaded", "spot catalog response is not an object")
}

func TestFloorQuantityAMissingStepIsRefused(t *testing.T) {
	msg := refusal(t, hydrated(t, floorPair("DOGE-USDT", 7, 8, nil)), "DOGE-USDT", models.QtyFromDecimal("1"))
	wantContains(t, msg, `catalog step_size for "DOGE-USDT" is missing`)

	msg = refusal(t, raw(floorPair("DOGE-USDT", 7, 8, "")), "DOGE-USDT", models.QtyFromDecimal("1"))
	wantContains(t, msg, `catalog step_size for "DOGE-USDT" is missing`)
}

func TestFloorQuantityAMissingScaleIsRefused(t *testing.T) {
	m := raw(map[string]any{"symbol": "DOGE-USDT", "symbol_id": float64(7), "step_size": "0.000001"})
	wantContains(t, refusal(t, m, "DOGE-USDT", models.QtyFromDecimal("1")),
		`catalog base_quantity_scale for "DOGE-USDT" is missing`)
}

func TestFloorQuantityAnInvalidScaleIsRefused(t *testing.T) {
	for _, scale := range []any{float64(-1), float64(37), "eight", 8.5, true} {
		pair := floorPair("DOGE-USDT", 7, 0, "0.000001")
		pair["base_quantity_scale"] = scale
		wantContains(t, refusal(t, raw(pair), "DOGE-USDT", models.QtyFromDecimal("1")),
			`catalog base_quantity_scale for "DOGE-USDT"`)
	}
}

func TestFloorQuantityAStepOfZeroOrLessIsRefused(t *testing.T) {
	for _, step := range []string{"0", "0.000", "-0.000001", "-1", "-0"} {
		wantContains(t, refusal(t, raw(floorPair("DOGE-USDT", 7, 8, step)), "DOGE-USDT", models.QtyFromDecimal("1")),
			`catalog step_size for "DOGE-USDT" must be positive`)
	}
}

func TestFloorQuantityAStepThatIsNotADecimalStringIsRefused(t *testing.T) {
	for _, step := range []any{"abc", "NaN", "Infinity", "1E-6", " 0.000001", 0.5, float64(1), true, []any{"1"}} {
		wantContains(t, refusal(t, raw(floorPair("DOGE-USDT", 7, 8, step)), "DOGE-USDT", models.QtyFromDecimal("1")),
			`catalog step_size for "DOGE-USDT" must be a positive decimal string`)
	}
}

func TestFloorQuantityAStepFinerThanTheScaleUnitIsRefused(t *testing.T) {
	for _, step := range []string{"0.000000001", "0.0000000015", "0." + strings.Repeat("0", 5000) + "1"} {
		msg := refusal(t, raw(floorPair("DOGE-USDT", 7, 8, step)), "DOGE-USDT", models.QtyFromDecimal("1"))
		wantContains(t, msg, "catalog step_size", "is not a whole number of base_quantity_scale 8 units")
		if len(msg) > 200 {
			t.Fatalf("error is %d characters; a long step must be shortened in it", len(msg))
		}
	}
}

func TestFloorQuantityAStepLargerThanAnyQuantityFloorsToZero(t *testing.T) {
	m := raw(floorPair("DOGE-USDT", 7, 8, "1"+strings.Repeat("0", 30)))
	wantContains(t, refusal(t, m, "DOGE-USDT", models.QtyFromDecimal("92233720368.54775807")), "floors to zero")
}

// referenceFloor is floor(value * 10^scale / step) * step in scale units,
// computed with big.Rat: the result the helper must return exactly.
func referenceFloor(value *big.Rat, scale int, stepUnits int64) *big.Int {
	unit := new(big.Rat).SetInt(pow10(scale))
	units := new(big.Rat).Mul(value, unit)
	steps := new(big.Int).Quo(units.Num(), new(big.Int).Mul(units.Denom(), big.NewInt(stepUnits)))
	return steps.Mul(steps, big.NewInt(stepUnits))
}

// decimalString writes n / 10^exp in plain notation.
func decimalString(n *big.Int, exp int) string {
	digits := n.String()
	if exp == 0 {
		return digits
	}
	if len(digits) <= exp {
		digits = strings.Repeat("0", exp-len(digits)+1) + digits
	}
	return digits[:len(digits)-exp] + "." + digits[len(digits)-exp:]
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

func TestFloorQuantityPropertyMatchesAnExactReference(t *testing.T) {
	rng := rand.New(rand.NewSource(0x5EED))
	checked, nearMax := 0, 0
	for i := 0; i < 5000; i++ {
		scale := rng.Intn(19)
		stepChoices := []int64{1, 2, 5, 10, 25, 100, 1000, 1 + rng.Int63n(1_000_000)}
		stepUnits := stepChoices[rng.Intn(len(stepChoices))]
		step := decimalString(big.NewInt(stepUnits), scale)
		m := raw(floorPair("X-Y", 1, scale, step))

		// The value in units of the scale is log-uniform over the int64
		// range, so every magnitude, past float64 precision too, is drawn
		// about as often; up to 12 more digits follow the scale.
		units := rng.Int63() >> rng.Intn(63)
		extra := rng.Intn(13)
		rawUnits := new(big.Int).Mul(big.NewInt(units), pow10(extra))
		rawUnits.Add(rawUnits, big.NewInt(rng.Int63n(pow10(extra).Int64())))
		in := models.QtyFromDecimal(decimalString(rawUnits, scale+extra))
		if rawUnits.IsInt64() && rng.Intn(2) == 0 {
			in = models.QtyFromScaled(models.MustQtyScaled(rawUnits.Int64()).WithScale(scale + extra))
		}
		value := new(big.Rat).SetFrac(rawUnits, pow10(scale+extra))
		want := referenceFloor(value, scale, stepUnits)

		out, err := m.FloorQuantityForSymbol("X-Y", in)
		if want.Sign() == 0 {
			if err == nil || !strings.Contains(err.Error(), "floors to zero") {
				t.Fatalf("case %d: %s at scale %d step %s: got %d, %v; want a floors-to-zero refusal", i, value.FloatString(scale+extra), scale, step, out.Scaled(), err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("case %d: %s at scale %d step %s: %v", i, value.FloatString(scale+extra), scale, step, err)
		}
		checked++
		if out.Scaled() > 1<<53 {
			nearMax++
		}
		if out.Scaled() != want.Int64() {
			t.Fatalf("case %d: %s at scale %d step %s = %d, want %s", i, value.FloatString(scale+extra), scale, step, out.Scaled(), want)
		}
		if s := out.Scale(); s == nil || *s != scale {
			t.Fatalf("case %d: scale %v, want %d", i, s, scale)
		}
		got := new(big.Rat).SetFrac(big.NewInt(out.Scaled()), pow10(scale))
		stepRat, _ := new(big.Rat).SetString(step)
		if got.Cmp(value) > 0 || out.Scaled()%stepUnits != 0 || new(big.Rat).Sub(value, got).Cmp(stepRat) >= 0 || got.Sign() <= 0 {
			t.Fatalf("case %d: %s floored to %s: off the grid, above the input, or a step or more below it", i, value.FloatString(scale+extra), got.FloatString(scale))
		}
	}
	if checked < 3000 || nearMax < 500 {
		t.Fatalf("only %d nonzero cases were checked, %d of them above 2^53 units, past float64 precision", checked, nearMax)
	}
}
