package engine

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"

	"github.com/sHyanorn/matching-engine/book"
)

// The command log of a symbol is a sequence of append-only segment files
// (D016, D072). Together they hold every command the symbol's book applied,
// in order, with OrderID and Timestamp filled in, so replaying them into a
// fresh book reproduces the book and its events exactly. Records are
// numbered from 1 in each symbol's log; a segment's name and header give
// the number of its first record.
//
// File layout, all integers little-endian:
//
//	<symbol>.log holds only a header:
//	header:  magic "MECMDLOG" | version u16 | symbol index u16 |
//	         ID symbol bits u8 | symbol length u8 | symbol
//	<symbol>.<first record, 16 lowercase hex digits>.seg holds records:
//	header:  the same header | first record u64
//	record:  payload length u32 | payload | CRC-32C of payload u32
//	payload: kind u8, plus 128 for a new order or an amend that must not
//	         trade with its account's own, and plus 32 for one with a stop
//	         price | side u8 | type u8 | tif u8 |
//	         order ID u64 | price i64 | qty i64 | timestamp i64 |
//	         account u32 | client_id length u8 | client_id
//
// An amend has no client_id. In its place, with its length, stands the
// number of the amend, u32 (D126). A stop price, i64, stands before the
// client_id or the number, and the length counts it too (D137).
//
// The account is the one that placed a new order, or that asked for a
// cancel or an amend (D061), and 0 for the operator's cancel; version 2
// added it.
// Version 3 added the number of low bits of an order ID that hold its
// symbol's index, 8 or 16 (D065, D066). Up to version 3 a symbol's log was
// one file, <symbol>.log, holding the header and every record; version 4
// moved the records into segments. At start the engine links a log of
// version 2 or 3 to the symbol's first segment, as it is, or renames it
// there where the link fails, and writes a new <symbol>.log in its place; a
// version 2 log's IDs hold the symbol in 8 bits (D070). Version 5 added
// three kinds of record: the operator's cancel, and a halt and a resumption
// of the symbol, which hold a time and nothing else and never reach the book
// (D093). It also added the 128: every new order of an earlier version could
// trade with its account's own (D095). Version 6 added the amend and the tif
// post_only (D125, D127), and version 7 the stop price (D137). A start goes on
// in a new segment if an earlier version made the last one, and changes neither
// that one nor a <symbol>.log of version 4 (D092). A log of version 1 or of a
// later version is refused.
//
// A crash can leave the last record incomplete. Reading stops there and
// reports a torn tail, which the engine truncates in the last segment;
// damage anywhere before the last record is reported as corruption instead
// (see readRecords).

const (
	logMagic   = "MECMDLOG"
	logVersion = 7
	segVersion = 4 // the first with segments

	payloadFixed = 4 + 4*8 + 4 + 1 // enums, four 64-bit fields, account, client_id length
	payloadMax   = payloadFixed + stopSize + MaxClientIDLen
	amendSize    = 4 // of an amend's number
	stopSize     = 8 // of a stop price

	minRecordSize  = 4 + payloadFixed + 4 // a record with no client_id
	segHeaderFixed = len(logMagic) + 2 + 2 + 1 + 1 + 8
)

// minSegmentSize is the smallest segment size that holds the segment header
// of each of symbols and one record.
func minSegmentSize(symbols []string) int64 {
	longest := 0
	for _, s := range symbols {
		longest = max(longest, len(s))
	}
	return int64(segHeaderFixed + longest + minRecordSize)
}

// noSelfTrade is added to the kind of a new order or an amend that must not
// trade with its account's own (book.Command.AllowSelfTrade).
const noSelfTrade = 128

// withStop is added to the kind of a new order or an amend with a stop price.
const withStop = 32

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrCorruptLog reports a command log that cannot be replayed safely.
var ErrCorruptLog = errors.New("engine: corrupt command log")

// logRecord is one command as stored in the log.
type logRecord struct {
	cmd      book.Command
	account  Account
	clientID string
	amend    uint32 // the number of an amend
}

// appendHeader appends the header of symbol's log, <symbol>.log.
func appendHeader(dst []byte, symbol string, index int, layout idLayout) []byte {
	dst = append(dst, logMagic...)
	dst = binary.LittleEndian.AppendUint16(dst, logVersion)
	dst = binary.LittleEndian.AppendUint16(dst, uint16(index))
	dst = append(dst, byte(layout), byte(len(symbol)))
	return append(dst, symbol...)
}

// appendSegHeader appends the header of symbol's segment whose first record
// is first.
func appendSegHeader(dst []byte, symbol string, index int, layout idLayout, first uint64) []byte {
	return binary.LittleEndian.AppendUint64(appendHeader(dst, symbol, index, layout), first)
}

// logHeader is what a log header says.
type logHeader struct {
	size    int64 // bytes
	version uint16
	layout  idLayout // of the order IDs
	symbol  string
	index   int
}

// readHeader reads the header of a log or, up to the first record number,
// of a segment, and checks that it is symbol's at index.
func readHeader(r io.Reader, symbol string, index int) (logHeader, error) {
	h, err := parseHeader(r)
	if err == nil && (h.symbol != symbol || h.index != index) {
		err = fmt.Errorf("engine: command log is for symbol %q at index %d, configured %q at index %d", h.symbol, h.index, symbol, index)
	}
	if err != nil {
		return logHeader{}, err
	}
	return h, nil
}

// parseHeader reads the header of any symbol's log or segment.
func parseHeader(r io.Reader) (logHeader, error) {
	var fixed [len(logMagic) + 2 + 2 + 2]byte
	start := fixed[:len(fixed)-1] // a version 2 header has no layout byte
	if _, err := io.ReadFull(r, start); err != nil {
		return logHeader{}, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
	}
	if string(fixed[:len(logMagic)]) != logMagic {
		return logHeader{}, fmt.Errorf("%w: not a command log: magic %q, want %q", ErrCorruptLog, fixed[:len(logMagic)], logMagic)
	}
	rest := fixed[len(logMagic):]
	h := logHeader{version: binary.LittleEndian.Uint16(rest), layout: layout8}
	nameLen := rest[4]
	switch v := h.version; {
	case v < 2:
		// A version 1 log cannot be converted (D061), so the way on is to
		// start from no logs.
		return logHeader{}, fmt.Errorf("engine: command log version %d, this engine reads 2 to %d and cannot convert it: "+
			"remove the data directory, or with compose run docker compose down -v, to start with empty books", v, logVersion)
	case v > logVersion:
		return logHeader{}, fmt.Errorf("engine: command log version %d, this engine reads 2 to %d", v, logVersion)
	case v > 2:
		if _, err := io.ReadFull(r, fixed[len(start):]); err != nil {
			return logHeader{}, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
		}
		h.layout, nameLen = idLayout(rest[4]), rest[5]
		if h.layout != layout8 && h.layout != layout16 {
			return logHeader{}, fmt.Errorf("engine: command log has order IDs with the symbol in %d bits, this engine reads 8 and 16", h.layout)
		}
		start = fixed[:]
	}
	name := make([]byte, nameLen)
	if _, err := io.ReadFull(r, name); err != nil {
		return logHeader{}, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
	}
	h.symbol, h.index = string(name), int(binary.LittleEndian.Uint16(rest[2:]))
	h.size = int64(len(start) + len(name))
	return h, nil
}

// readSegHeader reads and checks the header of symbol's segment that starts
// at record first. Segment 1 may have the header of a log of version 2 or 3,
// which the engine linked or renamed to it.
func readSegHeader(r io.Reader, symbol string, index int, first uint64) (logHeader, error) {
	h, err := readHeader(r, symbol, index)
	if err != nil {
		return logHeader{}, err
	}
	if h.version < segVersion {
		if first != 1 {
			return logHeader{}, fmt.Errorf("%w: a version %d header in the segment of record %d", ErrCorruptLog, h.version, first)
		}
		return h, nil
	}
	var b [8]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return logHeader{}, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
	}
	if got := binary.LittleEndian.Uint64(b[:]); got != first {
		return logHeader{}, fmt.Errorf("%w: segment header gives its first record as %d, its name %d", ErrCorruptLog, got, first)
	}
	h.size += 8
	return h, nil
}

func appendRecord(dst []byte, rec logRecord) []byte {
	start := len(dst)
	dst = append(dst, 0, 0, 0, 0) // payload length, filled in below
	c := rec.cmd
	kind := byte(c.Kind)
	if (c.Kind == book.CommandNewOrder || c.Kind == book.CommandAmend) && !c.AllowSelfTrade {
		kind |= noSelfTrade
	}
	extra := 0
	if c.StopPrice != 0 {
		kind |= withStop
		extra = stopSize
	}
	dst = append(dst, kind, byte(c.Side), byte(c.Type), byte(c.TIF))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.OrderID))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Price))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Qty))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Timestamp))
	dst = binary.LittleEndian.AppendUint32(dst, uint32(rec.account))
	if c.Kind == book.CommandAmend {
		extra += amendSize
	} else {
		extra += len(rec.clientID)
	}
	dst = append(dst, byte(extra))
	if c.StopPrice != 0 {
		dst = binary.LittleEndian.AppendUint64(dst, uint64(c.StopPrice))
	}
	if c.Kind == book.CommandAmend {
		dst = binary.LittleEndian.AppendUint32(dst, rec.amend)
	} else {
		dst = append(dst, rec.clientID...)
	}
	payload := dst[start+4:]
	binary.LittleEndian.PutUint32(dst[start:], uint32(len(payload)))
	return binary.LittleEndian.AppendUint32(dst, crc32.Checksum(payload, castagnoli))
}

// decodePayload decodes one record's payload, whose checksum has passed.
func decodePayload(p []byte) (logRecord, error) {
	if len(p) < payloadFixed || int(p[payloadFixed-1]) != len(p)-payloadFixed {
		return logRecord{}, fmt.Errorf("payload is %d bytes, want %d plus the length its client_id length byte states", len(p), payloadFixed)
	}
	le := binary.LittleEndian
	rec := logRecord{
		cmd: book.Command{
			Kind: book.CommandKind(p[0]), Side: book.Side(p[1]), Type: book.OrderType(p[2]), TIF: book.TIF(p[3]),
			OrderID:   book.OrderID(le.Uint64(p[4:])),
			Price:     book.Price(le.Uint64(p[12:])),
			Qty:       book.Qty(le.Uint64(p[20:])),
			Timestamp: int64(le.Uint64(p[28:])),
		},
		account: Account(le.Uint32(p[36:])),
	}
	kind, extra := rec.cmd.Kind&^(noSelfTrade|withStop), p[payloadFixed:]
	if kind != book.CommandNewOrder && kind != book.CommandAmend {
		rec.clientID = string(extra)
		return rec, nil
	}
	if rec.cmd.Kind&withStop != 0 {
		if len(extra) < stopSize {
			return logRecord{}, fmt.Errorf("%d bytes after a stop order's client_id length, which has no room for its stop price", len(extra))
		}
		if rec.cmd.StopPrice = book.Price(le.Uint64(extra)); rec.cmd.StopPrice == 0 {
			return logRecord{}, errors.New("a stop price of 0")
		}
		extra = extra[stopSize:]
	}
	rec.cmd.AllowSelfTrade = rec.cmd.Kind&noSelfTrade == 0
	rec.cmd.Kind = kind
	if kind == book.CommandNewOrder {
		rec.cmd.Owner, rec.clientID = uint32(rec.account), string(extra)
		return rec, nil
	}
	if len(extra) != amendSize {
		return logRecord{}, fmt.Errorf("the number of an amend is %d bytes, want %d", len(extra), amendSize)
	}
	rec.amend = le.Uint32(extra)
	return rec, nil
}

// readRecords reads the records that follow the header, from offset start
// of a file of size bytes, and calls fn for each in order. It returns the
// offset just past the last good record and whether the file ends in a
// torn record, one a crash cut short: a record that runs past the end of
// the file, the last record failing its checksum, or a tail of zero bytes
// wherever it starts (left by some file systems). Any other damage is
// ErrCorruptLog, because records after it could not be trusted to be the
// ones that were applied. That includes a length field over a whole
// record, which a crash does not leave (see wholeRecord).
func readRecords(r io.Reader, start, size int64, fn func(logRecord) error) (good int64, torn bool, err error) {
	br := bufio.NewReader(r)
	off := start
	var lenBuf [4]byte
	payload := make([]byte, payloadMax+4)
	for off < size {
		corrupt := func(why string) (int64, bool, error) {
			return off, false, fmt.Errorf("%w: record at offset %d: %s", ErrCorruptLog, off, why)
		}
		if size-off < 4 {
			return off, true, nil
		}
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return off, false, err
		}
		n := int64(binary.LittleEndian.Uint32(lenBuf[:]))
		if n < payloadFixed || n > payloadMax {
			if lenBuf == [4]byte{} {
				zero, err := zeros(br)
				if err != nil {
					return off, false, err
				}
				if zero {
					return off, true, nil
				}
			}
			return corrupt(fmt.Sprintf("payload length %d, want %d to %d", n, payloadFixed, payloadMax))
		}
		end := off + 4 + n + 4
		if end > size {
			rest := payload[:size-off-4]
			if _, err := io.ReadFull(br, rest); err != nil {
				return off, false, err
			}
			if wholeRecord(rest) {
				return corrupt(fmt.Sprintf("payload length %d over a whole record", n))
			}
			return off, true, nil
		}
		p := payload[:n+4]
		if _, err := io.ReadFull(br, p); err != nil {
			return off, false, err
		}
		if sum, stored := crc32.Checksum(p[:n], castagnoli), binary.LittleEndian.Uint32(p[n:]); sum != stored {
			// The last record, or one where a zero tail begins, was cut
			// short by a crash.
			cut := end == size
			if !cut {
				var err error
				if cut, err = zeros(br); err != nil {
					return off, false, err
				}
			}
			if cut {
				if wholeRecord(p) {
					return corrupt(fmt.Sprintf("payload length %d over a whole record", n))
				}
				return off, true, nil
			}
			return corrupt(fmt.Sprintf("checksum mismatch: stored %08x, computed %08x", stored, sum))
		}
		rec, err := decodePayload(p[:n])
		if err != nil {
			return corrupt(err.Error())
		}
		if err := fn(rec); err != nil {
			return corrupt(err.Error())
		}
		off = end
	}
	return off, false, nil
}

// wholeRecord reports whether rest, the bytes after a record's length
// field, begin with a whole record under the length its client_id length
// gives, checksum included. A crash cuts a record short but leaves its
// length field as written, so a whole record under a length that disagrees
// means the length field was damaged.
func wholeRecord(rest []byte) bool {
	if len(rest) < payloadFixed {
		return false
	}
	n := payloadFixed + int(rest[payloadFixed-1])
	return len(rest) >= n+4 && crc32.Checksum(rest[:n], castagnoli) == binary.LittleEndian.Uint32(rest[n:])
}

// zeros reports whether everything left in r is zero bytes.
func zeros(r io.Reader) (bool, error) {
	var buf [4096]byte
	for {
		n, err := r.Read(buf[:])
		if !bytes.Equal(buf[:n], make([]byte, n)) {
			return false, nil
		}
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}
