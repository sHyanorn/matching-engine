package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// readLimits reads the file of -limits-file, if it is set. Each line gives
// the limits of one of symbols, as "ACME price=100:20000 qty=1:5000", both
// ends included. A range left out is as wide as the engine allows. Blank
// lines and lines that start with # are skipped. The error names every line
// that is not so, that names a symbol not served or that names one again.
func readLimits(path string, symbols []string) (map[string]engine.Limits, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("engine: -limits-file: %w", err)
	}
	const unset = -1
	lineOf := make(map[string]int, len(symbols)) // where each symbol has its limits
	for _, s := range symbols {
		lineOf[s] = unset
	}
	limits := make(map[string]engine.Limits)
	var errs []error
	n := 0
	for line := range strings.Lines(string(data)) {
		n++
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		symbol := fields[0]
		l, err := parseLimits(fields[1:])
		switch first := lineOf[symbol]; first {
		case unset:
		case 0:
			err = fmt.Errorf("%q is not one of the engine's symbols", symbol)
		default:
			err = fmt.Errorf("%s again, after line %d", symbol, first)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("engine: -limits-file: %s line %d: %w", path, n, err))
			continue
		}
		limits[symbol], lineOf[symbol] = l, n
	}
	return limits, errors.Join(errs...)
}

// parseLimits reads the ranges of one line.
func parseLimits(ranges []string) (engine.Limits, error) {
	l := engine.NoLimits
	if len(ranges) == 0 {
		return l, errors.New("no limits, want price=LOW:HIGH, qty=LOW:HIGH or both")
	}
	seen := make(map[string]bool)
	for _, r := range ranges {
		name, value, _ := strings.Cut(r, "=")
		low, high, _ := strings.Cut(value, ":")
		lo, errLo := strconv.ParseInt(low, 10, 64)
		hi, errHi := strconv.ParseInt(high, 10, 64)
		if (name != "price" && name != "qty") || seen[name] || errLo != nil || errHi != nil {
			return l, fmt.Errorf("%q: want price=LOW:HIGH and qty=LOW:HIGH, each at most once and in whole numbers", r)
		}
		seen[name] = true
		if name == "price" {
			l.MinPrice, l.MaxPrice = book.Price(lo), book.Price(hi)
		} else {
			l.MinQty, l.MaxQty = book.Qty(lo), book.Qty(hi)
		}
	}
	return l, l.Validate()
}
