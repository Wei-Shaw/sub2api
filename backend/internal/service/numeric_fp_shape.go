package service

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// The prompt target is not a validity requirement. Keep only bounded integer
// tokens and a marker for other content, never the model's free-form text.
const (
	fpTextLimit  = 16 << 10
	fpMaxItems   = fpTextLimit / 2
	fpMaxInteger = 9007199254740991 // Exact round trip through browser JSON.
	fpMinNumeric = 328 / 2
)

var fpToken = regexp.MustCompile(`[+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`)

func fpParse(text string) (numbers []int, extra bool) {
	if len(text) > fpTextLimit || strings.TrimSpace(text) == "" {
		return nil, false
	}
	text = strings.Map(func(r rune) rune {
		switch {
		case r >= '０' && r <= '９':
			return r - '０' + '0'
		case r == '−' || r == '－':
			return '-'
		case r == '＋':
			return '+'
		case r == '．':
			return '.'
		}
		return r
	}, text)
	numbers = []int{}
	pos := 0
	const separators = " ,，、;；|\t\r\n　"
	for _, span := range fpToken.FindAllStringIndex(text, -1) {
		if strings.Trim(text[pos:span[0]], separators) != "" {
			extra = true
		}
		token := text[span[0]:span[1]]
		pos = span[1]
		n, err := strconv.ParseInt(token, 10, 64)
		if err != nil || n < -fpMaxInteger || n > fpMaxInteger {
			extra = true
			continue
		}
		if token[0] == '+' || (span[0] > 0 && text[span[0]-1] >= '0' && text[span[0]-1] <= '9') {
			extra = true
		}
		numbers = append(numbers, int(n))
	}
	return numbers, extra || strings.Trim(text[pos:], separators) != "" || len(numbers) == 0
}

// Compare instruction following separately from the numeric distribution.
// Each dimension uses the observed range, not a calibrated confidence interval.
type FPShape struct {
	MinCount, MaxCount     int
	MinOutside, MaxOutside int
	WithExtra              int
	Unusual                bool
}

func (s FPSample) outside() int {
	n := 0
	for _, v := range s.Numbers {
		if v < 1 || v > 355 {
			n++
		}
	}
	return n
}

func (s FPSample) numeric() bool {
	return len(s.Numbers)-s.outside() >= fpMinNumeric
}

func fpShape(target FPSample, samples []FPSample) *FPShape {
	b := &FPShape{MinCount: math.MaxInt, MinOutside: math.MaxInt}
	for _, s := range samples {
		n, o := len(s.Numbers), s.outside()
		b.MinCount = min(b.MinCount, n)
		b.MaxCount = max(b.MaxCount, n)
		b.MinOutside = min(b.MinOutside, o)
		b.MaxOutside = max(b.MaxOutside, o)
		if s.Extra {
			b.WithExtra++
		}
	}
	n, o := len(target.Numbers), target.outside()
	b.Unusual = n < b.MinCount || n > b.MaxCount || o < b.MinOutside || o > b.MaxOutside ||
		(target.Extra && b.WithExtra == 0) || (!target.Extra && b.WithExtra == len(samples))
	return b
}
