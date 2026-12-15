// Package publicid writes and reads public IDs as the API names them to
// people: the kind's prefix, an underscore and the base58 of the ID's value,
// such as "ord_XpsZERAyJ1Z" for an order or "acc_GirjJWxGoSZ" for an
// account. ConnectRPC carries the bare value (a fixed64, or decimal text for
// the unsigned 128-bit transfer and dust conversion IDs); the SDK takes and
// returns the prefixed form.
//
// Each kind's prefix is the id_prefix option of its polyester.api.IdKind
// value, and each public ID field names its kind with the id_kind option, so
// both come from the published contract, never from a list kept here.
package publicid

import (
	"math/big"
	"strings"
	"sync"

	apiopts "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/api"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Kind is the kind of resource a public ID names, a polyester.api.IdKind.
type Kind = apiopts.IdKind

// The kinds of public ID, the values of polyester.api.IdKind. Prefix
// returns each one's prefix. A kind a later contract adds is Kind(n) until
// it is named here; its prefix and its fields' kinds need no change.
const (
	Account            Kind = apiopts.IdKind_ID_KIND_ACCOUNT
	Order              Kind = apiopts.IdKind_ID_KIND_ORDER
	Trigger            Kind = apiopts.IdKind_ID_KIND_TRIGGER
	OrderList          Kind = apiopts.IdKind_ID_KIND_ORDER_LIST
	BatchRequest       Kind = apiopts.IdKind_ID_KIND_BATCH_REQUEST
	Transfer           Kind = apiopts.IdKind_ID_KIND_TRANSFER
	DustConversion     Kind = apiopts.IdKind_ID_KIND_DUST_CONVERSION
	Policy             Kind = apiopts.IdKind_ID_KIND_POLICY
	Invite             Kind = apiopts.IdKind_ID_KIND_INVITE
	AddressBookEntry   Kind = apiopts.IdKind_ID_KIND_ADDRESS_BOOK_ENTRY
	AddressBookTag     Kind = apiopts.IdKind_ID_KIND_ADDRESS_BOOK_TAG
	Counterparty       Kind = apiopts.IdKind_ID_KIND_COUNTERPARTY
	WhitelistEntry     Kind = apiopts.IdKind_ID_KIND_WHITELIST_ENTRY
	QuickSwap          Kind = apiopts.IdKind_ID_KIND_QUICK_SWAP
	Swap               Kind = apiopts.IdKind_ID_KIND_SWAP
	ReferralPartner    Kind = apiopts.IdKind_ID_KIND_REFERRAL_PARTNER
	AutoWithdrawRun    Kind = apiopts.IdKind_ID_KIND_AUTO_WITHDRAW_RUN
	FeeCredit          Kind = apiopts.IdKind_ID_KIND_FEE_CREDIT
	AllowlistChange    Kind = apiopts.IdKind_ID_KIND_ALLOWLIST_CHANGE
	PriceAlert         Kind = apiopts.IdKind_ID_KIND_PRICE_ALERT
	Notification       Kind = apiopts.IdKind_ID_KIND_NOTIFICATION
	StatusEvent        Kind = apiopts.IdKind_ID_KIND_STATUS_EVENT
	ChangelogChange    Kind = apiopts.IdKind_ID_KIND_CHANGELOG_CHANGE
	StatementExport    Kind = apiopts.IdKind_ID_KIND_STATEMENT_EXPORT
	ConnectedApp       Kind = apiopts.IdKind_ID_KIND_CONNECTED_APP
	Strategy           Kind = apiopts.IdKind_ID_KIND_STRATEGY
	Proposal           Kind = apiopts.IdKind_ID_KIND_PROPOSAL
	Backtest           Kind = apiopts.IdKind_ID_KIND_BACKTEST
	Bot                Kind = apiopts.IdKind_ID_KIND_BOT
	Listing            Kind = apiopts.IdKind_ID_KIND_LISTING
	FundsReturn        Kind = apiopts.IdKind_ID_KIND_FUNDS_RETURN
	Conversation       Kind = apiopts.IdKind_ID_KIND_CONVERSATION
	Message            Kind = apiopts.IdKind_ID_KIND_MESSAGE
	AssistantRun       Kind = apiopts.IdKind_ID_KIND_ASSISTANT_RUN
	Approval           Kind = apiopts.IdKind_ID_KIND_APPROVAL
	Memory             Kind = apiopts.IdKind_ID_KIND_MEMORY
	Image              Kind = apiopts.IdKind_ID_KIND_IMAGE
	Setup              Kind = apiopts.IdKind_ID_KIND_SETUP
	Flow               Kind = apiopts.IdKind_ID_KIND_FLOW
	APIKey             Kind = apiopts.IdKind_ID_KIND_API_KEY
	DustQuote          Kind = apiopts.IdKind_ID_KIND_DUST_QUOTE
	WithdrawBatch      Kind = apiopts.IdKind_ID_KIND_WITHDRAW_BATCH
	DailyClaim         Kind = apiopts.IdKind_ID_KIND_DAILY_CLAIM
	FundingChange      Kind = apiopts.IdKind_ID_KIND_FUNDING_CHANGE
	AutoWithdrawRule   Kind = apiopts.IdKind_ID_KIND_AUTO_WITHDRAW_RULE
	LiquidationReceipt Kind = apiopts.IdKind_ID_KIND_LIQUIDATION_RECEIPT
	LendingLoss        Kind = apiopts.IdKind_ID_KIND_LENDING_LOSS
	FundLot            Kind = apiopts.IdKind_ID_KIND_FUND_LOT
	LendingRequest     Kind = apiopts.IdKind_ID_KIND_LENDING_REQUEST
)

// Reason is why a text is no public ID of the kind asked for, as the
// contract's vectors name it.
type Reason string

// The reasons a public ID is refused.
const (
	// Malformed is a text that is not a prefix, an underscore and canonical
	// base58: empty, too long, with spaces, a prefix not in lower case, a
	// character outside the base58 alphabet or a leading "1" before other
	// digits (so each ID has one spelling).
	Malformed Reason = "malformed"
	// MissingKind is a text without a kind prefix, such as a bare base58 ID.
	MissingKind Reason = "missing_kind"
	// UnknownKind is a prefix no kind has.
	UnknownKind Reason = "unknown_kind"
	// WrongKind is the prefix of another kind.
	WrongKind Reason = "wrong_kind"
	// OutOfRange is a value above the kind's range: 2^64-1, or 2^128-1 for
	// the transfer and dust conversion kinds.
	OutOfRange Reason = "out_of_range"
)

// Error is a text refused as a public ID of Kind.
type Error struct {
	// Kind is the kind asked for.
	Kind Kind
	// Reason is why the text was refused.
	Reason Reason
	// Got is the prefix the text carries, without the underscore, for
	// WrongKind and UnknownKind; empty otherwise.
	Got string
}

func (e *Error) Error() string {
	want := Prefix(e.Kind) + "_"
	switch e.Reason {
	case MissingKind:
		return "public ID must start with " + quote(want) + "; got no kind prefix"
	case WrongKind, UnknownKind:
		return "public ID must start with " + quote(want) + "; got " + quote(e.Got+"_")
	case OutOfRange:
		return "public ID exceeds the " + quote(want) + " range"
	default:
		return "public ID must be " + quote(want) + " and canonical base58 (no spaces, no leading 1)"
	}
}

func quote(s string) string { return `"` + s + `"` }

// Prefix returns kind's prefix, without the underscore, such as "ord" for
// Order: the id_prefix option of its polyester.api.IdKind value. It is empty
// for a kind the contract gives no prefix.
func Prefix(kind Kind) string {
	return registry().prefixes[kind]
}

// KindOf returns the kind of public ID a field carries, its id_kind option,
// and false for a field that carries none.
func KindOf(field protoreflect.FieldDescriptor) (Kind, bool) {
	if field == nil {
		return 0, false
	}
	opts, ok := field.Options().(*descriptorpb.FieldOptions)
	if !ok || opts == nil || !proto.HasExtension(opts, apiopts.E_IdKind) {
		return 0, false
	}
	kind, _ := proto.GetExtension(opts, apiopts.E_IdKind).(apiopts.IdKind)
	return kind, kind != apiopts.IdKind_ID_KIND_UNSPECIFIED
}

// Wide reports whether kind's IDs are unsigned 128-bit values, which the
// wire carries as decimal text: transfers and dust conversions.
func Wide(kind Kind) bool {
	return kind == Transfer || kind == DustConversion
}

// Format writes id as a public ID of kind: Format(Order, 42) is "ord_jA".
// Zero is written "<prefix>_1", as the contract writes it; an SDK result
// leaves an unset ID empty instead.
func Format(kind Kind, id uint64) string {
	return Prefix(kind) + "_" + encode(new(big.Int).SetUint64(id))
}

// FormatDecimal writes decimal, an ID as the wire carries it in decimal text
// (the transfer and dust conversion IDs), as a public ID of kind:
// FormatDecimal(Transfer, "77001") is "xfr_Ptc". Text that is not canonical
// decimal (digits, no sign, no leading zero) is refused as Malformed, and a
// value above the kind's range as OutOfRange, with *Error.
func FormatDecimal(kind Kind, decimal string) (string, error) {
	if decimal == "" || (decimal[0] == '0' && len(decimal) > 1) || strings.Trim(decimal, "0123456789") != "" {
		return "", &Error{Kind: kind, Reason: Malformed}
	}
	value, _ := new(big.Int).SetString(decimal, 10)
	if value.Cmp(maxValue(kind)) > 0 {
		return "", &Error{Kind: kind, Reason: OutOfRange}
	}
	return Prefix(kind) + "_" + encode(value), nil
}

// Parse reads text, a public ID of kind such as "ord_XpsZERAyJ1Z", and
// returns the value the wire carries. Only the exact canonical spelling is
// read; anything else is refused with *Error: no prefix (a bare base58 ID),
// another kind's prefix, spaces, a leading "1" before other digits, or a
// value above 2^64-1. "<prefix>_1" reads as 0, which names nothing on the
// wire; the SDK's own parameters refuse it.
func Parse(kind Kind, text string) (uint64, error) {
	value, err := decode(kind, text)
	if err != nil {
		return 0, err
	}
	if !value.IsUint64() {
		return 0, &Error{Kind: kind, Reason: OutOfRange}
	}
	return value.Uint64(), nil
}

// ParseDecimal reads text, a public ID of kind, as Parse does, and returns
// its value as decimal text, as the wire carries the unsigned 128-bit
// transfer and dust conversion IDs: ParseDecimal(Transfer, "xfr_Ptc") is
// "77001".
func ParseDecimal(kind Kind, text string) (string, error) {
	value, err := decode(kind, text)
	if err != nil {
		return "", err
	}
	return value.String(), nil
}

// maxIDBytes is the longest public ID: the longest prefix ("setup", 5
// bytes), the underscore and the 22 base58 digits of 2^128-1.
const maxIDBytes = 28

func decode(kind Kind, text string) (*big.Int, error) {
	if text == "" || len(text) > maxIDBytes {
		return nil, &Error{Kind: kind, Reason: Malformed}
	}
	prefix, digits, ok := strings.Cut(text, "_")
	if !ok {
		return nil, &Error{Kind: kind, Reason: MissingKind}
	}
	if len(prefix) < 2 || len(prefix) > 5 || strings.Trim(prefix, "abcdefghijklmnopqrstuvwxyz") != "" {
		return nil, &Error{Kind: kind, Reason: Malformed}
	}
	got, known := registry().kinds[prefix]
	switch {
	case !known:
		return nil, &Error{Kind: kind, Reason: UnknownKind, Got: prefix}
	case got != kind:
		return nil, &Error{Kind: kind, Reason: WrongKind, Got: prefix}
	}
	if digits == "" || (digits[0] == '1' && len(digits) > 1) {
		return nil, &Error{Kind: kind, Reason: Malformed}
	}
	value := new(big.Int)
	for i := 0; i < len(digits); i++ {
		if base58Digits[digits[i]] == 0xFF {
			return nil, &Error{Kind: kind, Reason: Malformed}
		}
	}
	limit := maxValue(kind)
	for i := 0; i < len(digits); i++ {
		value.Mul(value, big58).Add(value, big.NewInt(int64(base58Digits[digits[i]])))
		if value.Cmp(limit) > 0 {
			return nil, &Error{Kind: kind, Reason: OutOfRange}
		}
	}
	return value, nil
}

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var big58 = big.NewInt(58)

// base58Digits maps each byte of the base58 alphabet to its digit value and
// every other byte to 0xFF.
var base58Digits = func() (table [256]byte) {
	for i := range table {
		table[i] = 0xFF
	}
	for i, c := range []byte(base58Alphabet) {
		table[c] = byte(i)
	}
	return table
}()

var (
	maxU64  = new(big.Int).SetUint64(^uint64(0))
	maxU128 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))
)

func maxValue(kind Kind) *big.Int {
	if Wide(kind) {
		return maxU128
	}
	return maxU64
}

func encode(value *big.Int) string {
	if value.Sign() == 0 {
		return "1"
	}
	var buf [32]byte
	i := len(buf)
	rest, digit := new(big.Int).Set(value), new(big.Int)
	for rest.Sign() > 0 {
		rest.QuoRem(rest, big58, digit)
		i--
		buf[i] = base58Alphabet[digit.Int64()]
	}
	return string(buf[i:])
}

type kindRegistry struct {
	prefixes map[Kind]string
	kinds    map[string]Kind
}

// registry reads every kind's id_prefix option once.
var registry = sync.OnceValue(func() kindRegistry {
	reg := kindRegistry{prefixes: map[Kind]string{}, kinds: map[string]Kind{}}
	values := apiopts.IdKind(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		value := values.Get(i)
		opts, ok := value.Options().(*descriptorpb.EnumValueOptions)
		if !ok || opts == nil {
			continue
		}
		prefix, _ := proto.GetExtension(opts, apiopts.E_IdPrefix).(string)
		if prefix == "" {
			continue
		}
		kind := Kind(value.Number())
		reg.prefixes[kind] = prefix
		reg.kinds[prefix] = kind
	}
	return reg
})
