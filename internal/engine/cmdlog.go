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

// The command log is one append-only file per symbol (D016). It holds
// every command the symbol's book applied, in order, with OrderID and
// Timestamp filled in, so replaying it into a fresh book reproduces the
// book and its events exactly.
//
// File layout, all integers little-endian:
//
//	header:  magic "MECMDLOG" | version u16 | symbol index u16 |
//	         ID symbol bits u8 | symbol length u8 | symbol
//	record:  payload length u32 | payload | CRC-32C of payload u32
//	payload: kind u8 | side u8 | type u8 | tif u8 | order ID u64 |
//	         price i64 | qty i64 | timestamp i64 | account u32 |
//	         client_id length u8 | client_id
//
// The account is the one that placed a new order, or that asked for a
// cancel (D061); version 2 added it. Version 3 added the number of low bits
// of an order ID that hold its symbol's index, 8 or 16 (D065, D066). A
// version 2 log, whose header has no such byte and whose IDs hold the
// symbol in 8 bits, is read and appended to as it is (D070); a log of
// version 1 or of a later version is refused.
//
// A crash can leave the last record incomplete. Reading stops there and
// reports a torn tail, which the engine truncates; damage anywhere before
// the last record is reported as corruption instead (see readRecords).

const (
	logMagic   = "MECMDLOG"
	logVersion = 3

	payloadFixed = 4 + 4*8 + 4 + 1 // enums, four 64-bit fields, account, client_id length
	payloadMax   = payloadFixed + MaxClientIDLen
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrCorruptLog reports a command log that cannot be replayed safely.
var ErrCorruptLog = errors.New("engine: corrupt command log")

// logRecord is one command as stored in the log.
type logRecord struct {
	cmd      book.Command
	account  Account
	clientID string
}

func appendHeader(dst []byte, symbol string, index int, layout idLayout) []byte {
	dst = append(dst, logMagic...)
	dst = binary.LittleEndian.AppendUint16(dst, logVersion)
	dst = binary.LittleEndian.AppendUint16(dst, uint16(index))
	dst = append(dst, byte(layout), byte(len(symbol)))
	return append(dst, symbol...)
}

// readHeader reads and checks the file header, and returns its length and
// the layout of the log's order IDs.
func readHeader(r io.Reader, symbol string, index int) (int64, idLayout, error) {
	var fixed [len(logMagic) + 2 + 2 + 2]byte
	start := fixed[:len(fixed)-1] // a version 2 header has no layout byte
	if _, err := io.ReadFull(r, start); err != nil {
		return 0, 0, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
	}
	if string(fixed[:len(logMagic)]) != logMagic {
		return 0, 0, fmt.Errorf("%w: not a command log: magic %q, want %q", ErrCorruptLog, fixed[:len(logMagic)], logMagic)
	}
	rest := fixed[len(logMagic):]
	layout, nameLen := layout8, rest[4]
	switch v := binary.LittleEndian.Uint16(rest); {
	case v < 2:
		// A version 1 log cannot be converted (D061), so the way on is to
		// start from no logs.
		return 0, 0, fmt.Errorf("engine: command log version %d, this engine reads 2 and %d and cannot convert it: "+
			"remove the data directory, or with compose run docker compose down -v, to start with empty books", v, logVersion)
	case v > logVersion:
		return 0, 0, fmt.Errorf("engine: command log version %d, this engine reads 2 and %d", v, logVersion)
	case v == logVersion:
		if _, err := io.ReadFull(r, fixed[len(start):]); err != nil {
			return 0, 0, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
		}
		layout, nameLen = idLayout(rest[4]), rest[5]
		if layout != layout8 && layout != layout16 {
			return 0, 0, fmt.Errorf("engine: command log has order IDs with the symbol in %d bits, this engine reads 8 and 16", layout)
		}
		start = fixed[:]
	}
	name := make([]byte, nameLen)
	if _, err := io.ReadFull(r, name); err != nil {
		return 0, 0, fmt.Errorf("%w: header: %w", ErrCorruptLog, err)
	}
	if got := int(binary.LittleEndian.Uint16(rest[2:])); string(name) != symbol || got != index {
		return 0, 0, fmt.Errorf("engine: command log is for symbol %q at index %d, configured %q at index %d", name, got, symbol, index)
	}
	return int64(len(start) + len(name)), layout, nil
}

func appendRecord(dst []byte, rec logRecord) []byte {
	start := len(dst)
	dst = append(dst, 0, 0, 0, 0) // payload length, filled in below
	c := rec.cmd
	dst = append(dst, byte(c.Kind), byte(c.Side), byte(c.Type), byte(c.TIF))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.OrderID))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Price))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Qty))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(c.Timestamp))
	dst = binary.LittleEndian.AppendUint32(dst, uint32(rec.account))
	dst = append(dst, byte(len(rec.clientID)))
	dst = append(dst, rec.clientID...)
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
	return logRecord{
		cmd: book.Command{
			Kind: book.CommandKind(p[0]), Side: book.Side(p[1]), Type: book.OrderType(p[2]), TIF: book.TIF(p[3]),
			OrderID:   book.OrderID(le.Uint64(p[4:])),
			Price:     book.Price(le.Uint64(p[12:])),
			Qty:       book.Qty(le.Uint64(p[20:])),
			Timestamp: int64(le.Uint64(p[28:])),
		},
		account:  Account(le.Uint32(p[36:])),
		clientID: string(p[payloadFixed:]),
	}, nil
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
