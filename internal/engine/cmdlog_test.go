package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/sHyanorn/matching-engine/book"
)

func sampleRecords() []logRecord {
	return []logRecord{
		{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(1, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 5, Timestamp: 1, Owner: 1}, account: 1, clientID: "c-1"},
		{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(2, 0), Side: book.Sell, Type: book.Market, TIF: book.FOK, Qty: book.MaxQty, Timestamp: math.MaxInt64, Owner: math.MaxUint32, AllowSelfTrade: true}, account: math.MaxUint32},
		{cmd: book.Command{Kind: book.CommandCancel, OrderID: makeOrderID(1, 0), Timestamp: math.MinInt64}, account: 1, clientID: strings.Repeat("x", MaxClientIDLen)},
		{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(1<<45-1, 0), Side: book.Buy, Type: book.Limit, TIF: book.IOC, Price: book.MaxPrice, Qty: 1, Timestamp: -7}},
	}
}

// encodeLog returns the first segment of symbol "A" at index 0 holding
// recs, and the offset where each record starts.
func encodeLog(recs []logRecord) ([]byte, []int64) {
	buf := appendSegHeader(nil, "A", 0, layout16, 1)
	var starts []int64
	for _, r := range recs {
		starts = append(starts, int64(len(buf)))
		buf = appendRecord(buf, r)
	}
	return buf, starts
}

// decodeLog reads a log produced by encodeLog.
func decodeLog(t *testing.T, data []byte) (recs []logRecord, good int64, torn bool, err error) {
	t.Helper()
	r := bytes.NewReader(data)
	h, err := readSegHeader(r, "A", 0, 1)
	if err != nil {
		return nil, 0, false, err
	}
	good, torn, err = readRecords(r, h.size, int64(len(data)), func(rec logRecord) error {
		recs = append(recs, rec)
		return nil
	})
	return recs, good, torn, err
}

func TestLogRoundTrip(t *testing.T) {
	want := append(sampleRecords(),
		logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(5, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 1, Qty: 1, StopPrice: book.MaxPrice, Owner: 2}, account: 2, clientID: strings.Repeat("y", MaxClientIDLen)},
		logRecord{cmd: book.Command{Kind: book.CommandAmend, OrderID: makeOrderID(5, 0), Price: 2, Qty: 1, StopPrice: 1}, account: 2, amend: math.MaxUint32})
	data, _ := encodeLog(want)
	got, good, torn, err := decodeLog(t, data)
	if err != nil || torn || good != int64(len(data)) {
		t.Fatalf("good %d of %d, torn %v, err %v", good, len(data), torn, err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("decoded\n%+v\nwant\n%+v", got, want)
	}
	// An empty log is just a header.
	if got, _, torn, err := decodeLog(t, appendSegHeader(nil, "A", 0, layout16, 1)); err != nil || torn || len(got) != 0 {
		t.Fatalf("empty log: %v, %v, %v", got, torn, err)
	}
}

// TestStopRecordRefused: a record whose checksum is right, but which says that
// it has a stop price and has none, is no record.
func TestStopRecordRefused(t *testing.T) {
	stop := logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(1, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 1, Qty: 1, StopPrice: 7}, clientID: "c"}
	payload := func(edit func(p []byte) []byte) []byte {
		b := appendRecord(nil, stop)
		return edit(b[4 : len(b)-4])
	}
	for want, p := range map[string][]byte{
		"a stop price of 0": payload(func(p []byte) []byte { clear(p[payloadFixed : payloadFixed+stopSize]); return p }),
		"no room":           payload(func(p []byte) []byte { p[payloadFixed-1] = 7; return p[:payloadFixed+7] }),
	} {
		if rec, err := decodePayload(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("decoded %+v, %v; want an error with %q", rec, err, want)
		}
	}
}

func TestLogHeaderMismatch(t *testing.T) {
	data := appendHeader(nil, "A", 0, layout16)
	for _, tc := range []struct {
		name   string
		data   []byte
		symbol string
		index  int
		want   string
	}{
		{"other symbol", data, "B", 0, `for symbol "A" at index 0`},
		{"other index", data, "A", 1, `for symbol "A" at index 0`},
		{"not a log", []byte("hello, world!!!"), "A", 0, `not a command log: magic "hello, w", want "MECMDLOG"`},
		{"version 1", append([]byte("MECMDLOG\x01\x00"), data[10:]...), "A", 0, "version 1, this engine reads 2 to 7 and cannot convert it: remove the data directory"},
		{"version 8", append([]byte("MECMDLOG\x08\x00"), data[10:]...), "A", 0, "version 8, this engine reads 2 to 7"},
		{"ID layout", append(slices.Clone(data[:12]), append([]byte{12}, data[13:]...)...), "A", 0, "symbol in 12 bits, this engine reads 8 and 16"},
		{"short", data[:5], "A", 0, "header"},
	} {
		_, err := readHeader(bytes.NewReader(tc.data), tc.symbol, tc.index)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	// A newer log needs a newer engine, not its data removed.
	_, err := readHeader(bytes.NewReader(append([]byte("MECMDLOG\x08\x00"), data[10:]...)), "A", 0)
	if err == nil || strings.Contains(err.Error(), "remove") {
		t.Errorf("version 8: err = %v, want no advice to remove the data", err)
	}
}

// A version 2 header has no layout byte: its IDs hold the symbol in 8 bits
// (D070).
func TestReadHeaderLayout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		log    string
		size   int64
		layout idLayout
	}{{"version 2", logV2, 14, layout8}, {"version 3", logV3, 15, layout16}} {
		data, err := hex.DecodeString(tc.log)
		if err != nil {
			t.Fatal(err)
		}
		h, err := readHeader(bytes.NewReader(data), "A", 3)
		if err != nil || h.size != tc.size || h.layout != tc.layout {
			t.Errorf("%s: header of %d bytes, layout %d, %v; want %d bytes, layout %d", tc.name, h.size, h.layout, err, tc.size, tc.layout)
		}
		// The engine renames such a log to segment 1, which reads it so.
		if h, err := readSegHeader(bytes.NewReader(data), "A", 3, 1); err != nil || h.size != tc.size || h.layout != tc.layout {
			t.Errorf("%s as segment 1: header of %d bytes, layout %d, %v", tc.name, h.size, h.layout, err)
		}
		if _, err := readSegHeader(bytes.NewReader(data), "A", 3, 2); !errors.Is(err, ErrCorruptLog) {
			t.Errorf("%s as segment 2: %v, want ErrCorruptLog", tc.name, err)
		}
	}
}

// A corrupt record's error shows what was found against what was expected.
func TestCorruptRecordErrorsShowTheValues(t *testing.T) {
	data, starts := encodeLog(sampleRecords())
	for _, tc := range []struct {
		name string
		at   int64
		want string
	}{
		{"checksum of a middle record", starts[2] - 1, "stored "},
		{"implausible length", starts[1] + 2, fmt.Sprintf("want %d to %d", payloadFixed, payloadMax)},
	} {
		bad := slices.Clone(data)
		bad[tc.at] ^= 0xff
		if _, _, _, err := decodeLog(t, bad); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

// TestLogTornTail cuts the log at every byte inside its last record: each
// cut is a torn tail that ends the log after the record before it.
func TestLogTornTail(t *testing.T) {
	recs := sampleRecords()
	data, starts := encodeLog(recs)
	last := starts[len(starts)-1]
	for cut := last + 1; cut < int64(len(data)); cut++ {
		got, good, torn, err := decodeLog(t, data[:cut])
		if err != nil || !torn || good != last || !slices.Equal(got, recs[:len(recs)-1]) {
			t.Fatalf("cut at %d: %d records, good %d (want %d), torn %v, err %v", cut, len(got), good, last, torn, err)
		}
	}
	// A cut exactly between records is a clean end.
	if got, _, torn, err := decodeLog(t, data[:last]); err != nil || torn || len(got) != len(recs)-1 {
		t.Fatalf("cut between records: %d records, torn %v, err %v", len(got), torn, err)
	}
}

func TestLogDamage(t *testing.T) {
	recs := sampleRecords()
	data, starts := encodeLog(recs)
	flip := func(at int64) []byte {
		d := slices.Clone(data)
		d[at] ^= 0x40
		return d
	}
	zero := func(from, to int64) []byte { // zero bytes [from, to)
		d := slices.Clone(data)
		clear(d[from:to])
		return d
	}
	// badIDLen makes the first record's client_id length byte disagree
	// with its payload length, under a valid checksum.
	badIDLen := func() []byte {
		d := slices.Clone(data)
		p := d[starts[0]+4 : starts[1]-4]
		p[payloadFixed-1]--
		binary.LittleEndian.PutUint32(d[starts[1]-4:], crc32.Checksum(p, castagnoli))
		return d
	}
	// setLen gives the record at start a payload length of n, in a copy
	// of the log cut at to.
	setLen := func(start, to int64, n uint32) []byte {
		d := slices.Clone(data[:to])
		binary.LittleEndian.PutUint32(d[start:], n)
		return d
	}
	end := int64(len(data))
	for _, tc := range []struct {
		name string
		data []byte
		torn bool // otherwise ErrCorruptLog
		good int64
	}{
		{"payload of the first record", flip(starts[0] + 10), false, starts[0]},
		{"account of the first record", flip(starts[0] + 4 + 36), false, starts[0]},
		{"account of the last record", flip(starts[3] + 4 + 39), true, starts[3]},
		{"checksum of a middle record", flip(starts[2] - 1), false, starts[1]},
		{"implausible length", flip(starts[1] + 2), false, starts[1]},
		{"payload of the last record", flip(int64(len(data)) - 6), true, starts[3]},
		{"zero-filled tail", append(slices.Clone(data), make([]byte, 300)...), true, int64(len(data))},
		{"zeros then data", append(append(slices.Clone(data), make([]byte, 8)...), 1), false, int64(len(data))},
		{"zero tail from inside a record", zero(starts[1]+10, end), true, starts[1]},
		{"zero tail from a length's nonzero byte", zero(starts[2], end), true, starts[2]},
		{"zeros inside, data after", zero(starts[1]+10, starts[3]), false, starts[1]},
		{"client_id length", badIDLen(), false, starts[0]},
		// A whole record under a length that runs to or past the end.
		{"length of the last record, past the end", flip(starts[3]), false, starts[3]},
		{"length up to the end, over a whole record", setLen(starts[0], starts[2], uint32(starts[2]-starts[0]-8)), false, starts[0]},
	} {
		_, good, torn, err := decodeLog(t, tc.data)
		switch {
		case tc.torn && (err != nil || !torn):
			t.Errorf("%s: torn %v, err %v; want a torn tail", tc.name, torn, err)
		case !tc.torn && !errors.Is(err, ErrCorruptLog):
			t.Errorf("%s: torn %v, err %v; want ErrCorruptLog", tc.name, torn, err)
		case good != tc.good:
			t.Errorf("%s: good %d, want %d", tc.name, good, tc.good)
		}
	}
}

// A read that fails while the tail is checked is an I/O error to report as
// it is, not damage to the log.
func TestReadErrorInTheTailIsNotCorruption(t *testing.T) {
	data, starts := encodeLog(sampleRecords())
	badSum := slices.Clone(data)
	badSum[starts[2]-1] ^= 0xff
	zeroLen := append(slices.Clone(data), 0, 0, 0, 0)
	boom := errors.New("disk read failed")
	for _, tc := range []struct {
		name string
		body []byte
		size int64
	}{
		{"checksum of a middle record", badSum[starts[0]:starts[2]], int64(len(data))},
		{"zero length field", zeroLen[starts[0]:], int64(len(zeroLen)) + 8},
	} {
		r := io.MultiReader(bytes.NewReader(tc.body), iotest.ErrReader(boom))
		_, _, err := readRecords(r, starts[0], tc.size, func(logRecord) error { return nil })
		if !errors.Is(err, boom) || errors.Is(err, ErrCorruptLog) {
			t.Errorf("%s: err = %v, want the read error and no ErrCorruptLog", tc.name, err)
		}
	}
}

// TestEngineRecoversTornLog appends half a record to a log, as a crash in
// the middle of a write would, and checks that the engine starts, drops
// the partial record from the file, warns with the symbol and the number
// of bytes dropped, and keeps logging after it.
func TestEngineRecoversTornLog(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: dir}
	e, _ := New(cfg)
	if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Sell, 100, 5)); err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	path := segPath(dir, "A", 1)
	intact, _ := os.ReadFile(path)
	half := appendRecord(nil, logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: makeOrderID(1, 0), Timestamp: 9}})
	if err := os.WriteFile(path, append(slices.Clone(intact), half[:len(half)/2]...), 0o644); err != nil {
		t.Fatal(err)
	}

	var logs lockedBuffer
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	e2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, intact) {
		t.Fatalf("log is %d bytes after recovery, want the intact %d", len(got), len(intact))
	}
	if warns := logRecords(t, logs.String(), slog.LevelWarn); len(warns) != 1 || warns[0]["symbol"] != "A" || warns[0]["bytes"] != float64(len(half)/2) {
		t.Fatalf("warnings = %v, want one with symbol A and bytes %d", warns, len(half)/2)
	}
	if _, found, _ := e2.Order(ctx, makeOrderID(1, 0)); !found {
		t.Fatal("the order before the torn record was lost")
	}
	if _, err := e2.PlaceOrder(ctx, limitOrder("A", book.Buy, 90, 1)); err != nil {
		t.Fatal(err)
	}
	mustClose(t, e2)
	e3, err := New(cfg) // the record written after recovery replays too
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e3)
	if d, _ := e3.Depth(ctx, "A", 10); len(d.Bids) != 1 || len(d.Asks) != 1 {
		t.Fatalf("depth after second restart = %+v", d)
	}
}

// A damaged length that runs a record past the end of the file is not a
// torn tail when the record under it is whole: New refuses the log rather
// than drop that record and the ones after it.
func TestEngineRefusesDamagedLength(t *testing.T) {
	order := func(counter uint64, price book.Price) logRecord {
		return logRecord{cmd: book.Command{
			Kind: book.CommandNewOrder, OrderID: makeOrderID(counter, 0),
			Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: price, Qty: 1, Timestamp: 1,
		}}
	}
	data := appendSegHeader(nil, "A", 0, layout16, 1)
	data = appendRecord(data, order(1, 100))
	second := len(data)
	data = appendRecord(data, order(2, 101))
	data = appendRecord(data, order(3, 102)) // intact and checksummed; never touched below
	if data[second] != payloadFixed {
		t.Fatalf("length byte is %d, want %d", data[second], payloadFixed)
	}
	data[second] ^= 0x40 // 37 -> 101: still a plausible payload length
	dir := t.TempDir()
	path := segPath(dir, "A", 1)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
	if err == nil {
		d, _ := e.Depth(context.Background(), "A", 10)
		after, _ := os.ReadFile(path)
		_ = e.Close()
		t.Fatalf("New accepted a log damaged before its last record: %d bid levels, log cut from %d to %d bytes",
			len(d.Bids), len(data), len(after))
	}
	if !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("New = %v, want ErrCorruptLog", err)
	}
}

// TestEngineRefusesBadLogs checks that New fails, rather than starting with
// a wrong book, when a log holds something the engine never writes.
func TestEngineRefusesBadLogs(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  logRecord
		want string
	}{
		{"invalid command", logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(1, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100}}, "invalid"},
		{"order of another symbol", logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(1, 3), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}}, "another symbol"},
	} {
		dir := t.TempDir()
		writeLog(t, dir, tc.rec)
		_, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
		if !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: New err = %v", tc.name, err)
		}
	}
	// A log written for another symbol order.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "A.log"), appendHeader(nil, "A", 1, layout16), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Symbols: []string{"A"}, DataDir: dir}); err == nil || !strings.Contains(err.Error(), "index 1") {
		t.Errorf("reordered symbols: New err = %v", err)
	}
	// A log without even a header: a new log is renamed into place with
	// its header written, so the engine never leaves one.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "A.log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if e, err := New(Config{Symbols: []string{"A"}, DataDir: dir}); !errors.Is(err, ErrCorruptLog) {
		t.Errorf("empty log: New err = %v", err)
		if err == nil {
			mustClose(t, e)
		}
	}
}

// mustClose closes e and fails t if Close reports an error.
func mustClose(t *testing.T, e *Engine) {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Error(err)
	}
}

// TestLogFormatGolden pins the on-disk format byte for byte: symbol "A"
// at index 3, its log and its segment of record 9 holding eight records. The
// expected bytes were produced by an independent implementation of the
// layout documented in cmdlog.go, which also reproduces from the first five
// segV6, from the first four segV5, and from the first two segV4, logV3 and logV2, the second of them with 8-bit symbol indexes, and
// logV1 from those without their accounts. Any change here needs a new
// logVersion.
func TestLogFormatGolden(t *testing.T) {
	recs := []logRecord{
		{cmd: book.Command{Kind: book.CommandNewOrder, Side: book.Sell, Type: book.Limit, TIF: book.IOC, OrderID: makeOrderID(7, 3), Price: 100, Qty: 5, Timestamp: -2, Owner: 7, AllowSelfTrade: true}, account: 7, clientID: "c-1"},
		{cmd: book.Command{Kind: book.CommandNewOrder, Side: book.Buy, Type: book.Market, TIF: book.FOK, OrderID: makeOrderID(8, 3), Qty: 9, Timestamp: 1730000000000000000, Owner: 0xfffffffe, AllowSelfTrade: true}, account: 0xfffffffe},
		{cmd: book.Command{Kind: book.CommandOperatorCancel, OrderID: makeOrderID(7, 3), Timestamp: 5}},
		{cmd: book.Command{Kind: book.CommandNewOrder, Side: book.Sell, Type: book.Limit, TIF: book.GTC, OrderID: makeOrderID(9, 3), Price: 100, Qty: 4, Timestamp: 6, Owner: 7}, account: 7},
		{cmd: book.Command{Kind: book.CommandAmend, OrderID: makeOrderID(9, 3), Price: 101, Qty: 3, Timestamp: 7}, account: 7, amend: 2},
		{cmd: book.Command{Kind: book.CommandNewOrder, Side: book.Buy, Type: book.Limit, TIF: book.GTC, OrderID: makeOrderID(10, 3), Price: 106, Qty: 4, Timestamp: 8, Owner: 7, StopPrice: 105}, account: 7, clientID: "c-2"},
		{cmd: book.Command{Kind: book.CommandNewOrder, Side: book.Sell, Type: book.Market, TIF: book.IOC, OrderID: makeOrderID(11, 3), Qty: 2, Timestamp: 9, Owner: 8, StopPrice: 95, AllowSelfTrade: true}, account: 8},
		{cmd: book.Command{Kind: book.CommandAmend, OrderID: makeOrderID(11, 3), Qty: 1, Timestamp: 10, StopPrice: 96, AllowSelfTrade: true}, account: 8, amend: 1},
	}
	buf := appendSegHeader(nil, "A", 3, layout16, 9)
	for _, r := range recs {
		buf = appendRecord(buf, r)
	}
	if got := hex.EncodeToString(appendHeader(nil, "A", 3, layout16)); got != logV7 {
		t.Errorf("log bytes changed:\n got %s\nwant %s", got, logV7)
	}
	if got := hex.EncodeToString(buf); got != segV7 {
		t.Errorf("segment bytes changed:\n got %s\nwant %s", got, segV7)
	}
	// Versions 4 to 6 are read the same.
	for _, old := range []struct {
		version uint16
		seg     string
		recs    []logRecord
	}{{4, segV4, recs[:2]}, {5, segV5, recs[:4]}, {6, segV6, recs[:5]}} {
		b, err := hex.DecodeString(old.seg)
		if err != nil {
			t.Fatal(err)
		}
		r := bytes.NewReader(b)
		h, err := readSegHeader(r, "A", 3, 9)
		var read []logRecord
		if err == nil {
			_, _, err = readRecords(r, h.size, int64(len(b)), func(rec logRecord) error { read = append(read, rec); return nil })
		}
		if err != nil || h.version != old.version || !slices.Equal(read, old.recs) {
			t.Errorf("version %d: version %d with %+v, %v; want %+v", old.version, h.version, read, err, old.recs)
		}
	}
}

// logV7 and segV7 are the log and segment of TestLogFormatGolden. segV6 is
// the segment in version 6, which has no stop price and so not the last three
// records, segV5 in version 5, which has no amend either, and segV4 in version 4, which has no operator's cancel and no order that must not trade
// with its account's own either.
const (
	logV7 = "4d45434d444c4f4707000300100141"
	segV7 = "4d45434d444c4f470700030010014109000000000000002c00000001020102030007000000000064000000000000000500000000000000feffffffffffffff0700000003632d3195a04fee290000000101020303000800000000000000000000000000090000000000000000006d85d5310218feffffff00d7032998290000000300000003000700000000000000000000000000000000000000000005000000000000000000000000702681e32900000081020101030009000000000064000000000000000400000000000000060000000000000007000000005d0ab9c92d000000840000000300090000000000650000000000000003000000000000000700000000000000070000000402000000ac42df4334000000a101010103000a00000000006a0000000000000004000000000000000800000000000000070000000b6900000000000000632d321e052cc9310000002102020203000b000000000000000000000000000200000000000000090000000000000008000000085f000000000000002d31a4ef350000002400000003000b0000000000000000000000000001000000000000000a00000000000000080000000c6000000000000000010000002d730b27"
	segV6 = "4d45434d444c4f470600030010014109000000000000002c00000001020102030007000000000064000000000000000500000000000000feffffffffffffff0700000003632d3195a04fee290000000101020303000800000000000000000000000000090000000000000000006d85d5310218feffffff00d7032998290000000300000003000700000000000000000000000000000000000000000005000000000000000000000000702681e32900000081020101030009000000000064000000000000000400000000000000060000000000000007000000005d0ab9c92d000000840000000300090000000000650000000000000003000000000000000700000000000000070000000402000000ac42df43"
	segV5 = "4d45434d444c4f470500030010014109000000000000002c00000001020102030007000000000064000000000000000500000000000000feffffffffffffff0700000003632d3195a04fee290000000101020303000800000000000000000000000000090000000000000000006d85d5310218feffffff00d7032998290000000300000003000700000000000000000000000000000000000000000005000000000000000000000000702681e32900000081020101030009000000000064000000000000000400000000000000060000000000000007000000005d0ab9c9"
	segV4 = "4d45434d444c4f470400030010014109000000000000002c00000001020102030007000000000064000000000000000500000000000000feffffffffffffff0700000003632d3195a04fee290000000101020303000800000000000000000000000000090000000000000000006d85d5310218feffffff00d7032998"
)

// logV3 is a version 3 log of the records of TestLogFormatGolden.
const logV3 = "4d45434d444c4f47030003001001412c00000001020102030007000000000064000000000000000500000000000000feffffffffffffff0700000003632d3195a04fee290000000101020303000800000000000000000000000000090000000000000000006d85d5310218feffffff00d7032998"

// logV2 is the log of TestLogFormatGolden in version 2, whose order IDs
// held the symbol in 8 bits.
const logV2 = "4d45434d444c4f470200030001412c00000001020102030700000000000064000000000000000500000000000000feffffffffffffff0700000003632d31feb0f7c3290000000101020303080000000000000000000000000000090000000000000000006d85d5310218feffffff002f6f7808"

// logV1 is the log of TestLogFormatGolden in version 1, which had no
// accounts: symbol "A" at index 3, then the same two records.
const logV1 = "4d45434d444c4f470100030001412800000001020102030700000000000064000000000000000500000000000000feffffffffffffff03632d31f6d76ffc250000000101020303080000000000000000000000000000090000000000000000006d85d531021800afdb0d44"

// A version 1 log cannot say who placed its orders, so the engine refuses
// it (D061) and leaves the file as it was.
func TestEngineRefusesLogV1(t *testing.T) {
	data, err := hex.DecodeString(logV1)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "A.log")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Symbols: []string{"X", "Y", "Z", "A"}, DataDir: dir})
	if err == nil {
		mustClose(t, e)
	}
	if err == nil || !strings.Contains(err.Error(), "command log version 1, this engine reads 2 to 7") {
		t.Fatalf("New err = %v, want a refusal of version 1", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, data) {
		t.Fatalf("the refused log changed: err %v, %d bytes, want %d", err, len(after), len(data))
	}
}

// writeLog writes the first segment of symbol "A" at index 0 holding recs
// to dir.
func writeLog(t *testing.T, dir string, recs ...logRecord) {
	t.Helper()
	data, _ := encodeLog(recs)
	if err := os.WriteFile(segPath(dir, "A", 1), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRestartCounterFromNewOrdersOnly restores the ID counter from a log
// with no ID reservation: it is the highest counter of a logged new order,
// even when the last record is a cancel of a lower ID or names an ID far
// above anything issued.
func TestRestartCounterFromNewOrdersOnly(t *testing.T) {
	ctx := context.Background()
	order := func(counter uint64) logRecord {
		return logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(counter, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1, Timestamp: 1}}
	}
	cancelOf := func(id book.OrderID) logRecord {
		return logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: id, Timestamp: 2}}
	}
	for _, tc := range []struct {
		name string
		recs []logRecord
		want uint64 // counter of the next ID
	}{
		{"cancel of a lower ID last", []logRecord{order(1), order(2), cancelOf(makeOrderID(1, 0))}, 3},
		{"cancel of a huge ID", []logRecord{order(1), cancelOf(makeOrderID(1<<40, 0)), cancelOf(0xFFFFFFFFFFFFFF00)}, 2},
	} {
		dir := t.TempDir()
		writeLog(t, dir, tc.recs...)
		e, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 90, 1))
		if err != nil || counterOf(r.OrderID) != tc.want {
			t.Errorf("%s: next ID has counter %d, err %v; want %d", tc.name, counterOf(r.OrderID), err, tc.want)
		}
		mustClose(t, e)
	}
}

// TestIDsNotReusedAfterLostTail loses the end of a log, as a machine crash
// before fsync would, and checks that IDs issued before the crash are not
// issued again: the reservation in DataDir/ids outlives the log tail.
func TestIDsNotReusedAfterLostTail(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: dir}
	e, _ := New(cfg)
	path := segPath(dir, "A", 1)
	issued := map[book.OrderID]bool{}
	var keep int64
	for i := range 10 {
		if i == 3 {
			info, _ := os.Stat(path)
			keep = info.Size()
		}
		r, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1))
		if err != nil {
			t.Fatal(err)
		}
		issued[r.OrderID] = true
	}
	mustClose(t, e)
	if err := os.Truncate(path, keep); err != nil { // the last 7 orders are lost
		t.Fatal(err)
	}
	e2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e2)
	for range 20 {
		r, err := e2.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1))
		if err != nil || issued[r.OrderID] {
			t.Fatalf("ID %d reissued after a lost tail (err %v)", r.OrderID, err)
		}
	}
}

func TestIDStoreRefusesCorruption(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ids"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Symbols: []string{"A"}, DataDir: dir}); !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), "ids file") {
		t.Fatalf("New with a corrupt ids file: err = %v, want ErrCorruptLog naming the ids file", err)
	}
}

// TestLeftoverTempLog starts from a directory where a crash interrupted
// the creation of a log: only the temporary file exists. New replaces it.
func TestLeftoverTempLog(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "A.log.tmp"), make([]byte, 7), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	data, _ := os.ReadFile(filepath.Join(dir, "A.log"))
	if !bytes.Equal(data, appendHeader(nil, "A", 0, layout16)) {
		t.Fatalf("A.log = %x, want just a header", data)
	}
}
