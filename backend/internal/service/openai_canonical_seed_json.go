package service

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"slices"
	"unicode"
	"unsafe"
)

const (
	canonicalSeedJSONMaxDepth      = 1000
	canonicalSeedJSONMinScanBudget = 64 << 10
	canonicalSeedJSONScanBudgetMul = 8
)

// writeCanonicalSeedJSON 将 JSON 文本按与 encoding/json (Unmarshal 到 any 再 Marshal)
// 字节等价的规范形态流式写入 w，避免为内联 base64 图片等大字符串分配中间副本。
// 输入不是合法 JSON、嵌套超过上限或嵌套对象重扫超出字节预算时返回 false，调用方回退到完整解码路径。
func writeCanonicalSeedJSON(w io.Writer, raw string) bool {
	if len(raw) == 0 {
		return true
	}
	pos := skipCanonicalJSONSpace(raw, 0)
	if pos >= len(raw) {
		return false
	}
	budget := max(len(raw)*canonicalSeedJSONScanBudgetMul, canonicalSeedJSONMinScanBudget)
	end, ok := streamCanonicalJSONValue(w, raw, pos, 0, &budget)
	if !ok {
		return false
	}
	end = skipCanonicalJSONSpace(raw, end)
	return end == len(raw)
}

func skipCanonicalJSONSpace(raw string, pos int) int {
	for pos < len(raw) {
		switch raw[pos] {
		case ' ', '\t', '\n', '\r':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func writeStringNoCopy(w io.Writer, s string) {
	if len(s) == 0 {
		return
	}
	_, _ = w.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
}

// scanCanonicalJSONString 扫描从 raw[start]（必须是 '"'）开始的 JSON 字符串。
// plain 为 true 表示区间内不含转义、控制字节、非 ASCII 字节以及 HTML 转义字符（<, >, &），
// 因此 raw[start:end] 与 encoding/json.Marshal 编码结果字节完全一致。
func scanCanonicalJSONString(raw string, start int) (end int, plain bool, ok bool) {
	if start >= len(raw) || raw[start] != '"' {
		return 0, false, false
	}
	plain = true
	i := start + 1
	for i < len(raw) {
		c := raw[i]
		if c == '"' {
			return i + 1, plain, true
		}
		if c == '\\' {
			plain = false
			i += 2
			if i > len(raw) {
				return 0, false, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false, false
		}
		if c >= 0x80 || c == '<' || c == '>' || c == '&' {
			plain = false
		}
		i++
	}
	return 0, false, false
}

func isCanonicalJSONDelimiter(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', ',', ']', '}':
		return true
	default:
		return false
	}
}

func scanCanonicalJSONNumber(raw string, start int) (int, bool) {
	end := start
	for end < len(raw) && !isCanonicalJSONDelimiter(raw[end]) {
		end++
	}
	if end == start {
		return 0, false
	}
	return end, true
}

func scanCanonicalJSONLiteral(raw string, start int, lit string) (int, bool) {
	end := start + len(lit)
	if end > len(raw) || raw[start:end] != lit {
		return 0, false
	}
	if end < len(raw) && !isCanonicalJSONDelimiter(raw[end]) {
		return 0, false
	}
	return end, true
}

// scanCanonicalJSONValue 在不分配值副本的前提下验证并跳过一个 JSON 值，返回其字节区间。
// budget 限制深层嵌套对象下的累计重扫字节量，超额立即中止并交由调用方走线性回退路径。
func scanCanonicalJSONValue(raw string, pos int, depth int, budget *int) (valStart, valEnd int, plainStr bool, ok bool) {
	if depth > canonicalSeedJSONMaxDepth || *budget < 0 {
		return 0, 0, false, false
	}
	skipSpace := func(p int) (int, bool) {
		next := skipCanonicalJSONSpace(raw, p)
		*budget -= next - p
		return next, *budget >= 0
	}
	var withinBudget bool
	pos, withinBudget = skipSpace(pos)
	if !withinBudget || pos >= len(raw) {
		return 0, 0, false, false
	}
	charge := func(n int) bool {
		*budget -= n
		return *budget >= 0
	}
	switch raw[pos] {
	case '"':
		end, plain, valid := scanCanonicalJSONString(raw, pos)
		if !valid || !charge(end-pos) {
			return 0, 0, false, false
		}
		return pos, end, plain, true
	case '{':
		if !charge(1) {
			return 0, 0, false, false
		}
		i, within := skipSpace(pos + 1)
		if !within {
			return 0, 0, false, false
		}
		if i < len(raw) && raw[i] == '}' {
			if !charge(1) {
				return 0, 0, false, false
			}
			return pos, i + 1, false, true
		}
		for {
			keyEnd, _, valid := scanCanonicalJSONString(raw, i)
			if !valid || !charge(keyEnd-i) {
				return 0, 0, false, false
			}
			i, within = skipSpace(keyEnd)
			if !within || i >= len(raw) || raw[i] != ':' || !charge(1) {
				return 0, 0, false, false
			}
			_, ve, _, valid := scanCanonicalJSONValue(raw, i+1, depth+1, budget)
			if !valid {
				return 0, 0, false, false
			}
			i, within = skipSpace(ve)
			if !within || i >= len(raw) {
				return 0, 0, false, false
			}
			if raw[i] == '}' {
				if !charge(1) {
					return 0, 0, false, false
				}
				return pos, i + 1, false, true
			}
			if raw[i] != ',' || !charge(1) {
				return 0, 0, false, false
			}
			i, within = skipSpace(i + 1)
			if !within {
				return 0, 0, false, false
			}
		}
	case '[':
		if !charge(1) {
			return 0, 0, false, false
		}
		i, within := skipSpace(pos + 1)
		if !within {
			return 0, 0, false, false
		}
		if i < len(raw) && raw[i] == ']' {
			if !charge(1) {
				return 0, 0, false, false
			}
			return pos, i + 1, false, true
		}
		for {
			_, ve, _, valid := scanCanonicalJSONValue(raw, i, depth+1, budget)
			if !valid {
				return 0, 0, false, false
			}
			i, within = skipSpace(ve)
			if !within || i >= len(raw) {
				return 0, 0, false, false
			}
			if raw[i] == ']' {
				if !charge(1) {
					return 0, 0, false, false
				}
				return pos, i + 1, false, true
			}
			if raw[i] != ',' || !charge(1) {
				return 0, 0, false, false
			}
			i, within = skipSpace(i + 1)
			if !within {
				return 0, 0, false, false
			}
		}
	case 't':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "true")
		if !valid || !charge(end-pos) {
			return 0, 0, false, false
		}
		return pos, end, false, true
	case 'f':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "false")
		if !valid || !charge(end-pos) {
			return 0, 0, false, false
		}
		return pos, end, false, true
	case 'n':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "null")
		if !valid || !charge(end-pos) {
			return 0, 0, false, false
		}
		return pos, end, false, true
	default:
		if raw[pos] == '-' || (raw[pos] >= '0' && raw[pos] <= '9') {
			end, valid := scanCanonicalJSONNumber(raw, pos)
			if !valid || !charge(end-pos) {
				return 0, 0, false, false
			}
			return pos, end, false, true
		}
		return 0, 0, false, false
	}
}

type canonicalJSONObjField struct {
	key      string
	encKey   string
	valStart int
	valEnd   int
	plainStr bool
	order    int
}

func streamCanonicalJSONValue(w io.Writer, raw string, pos int, depth int, budget *int) (int, bool) {
	if depth > canonicalSeedJSONMaxDepth || *budget < 0 {
		return 0, false
	}
	pos = skipCanonicalJSONSpace(raw, pos)
	if pos >= len(raw) {
		return 0, false
	}
	switch raw[pos] {
	case '"':
		end, plain, valid := scanCanonicalJSONString(raw, pos)
		if !valid {
			return 0, false
		}
		if plain {
			writeStringNoCopy(w, raw[pos:end])
			return end, true
		}
		var s string
		if err := json.Unmarshal(unsafe.Slice(unsafe.StringData(raw[pos:end]), end-pos), &s); err != nil {
			return 0, false
		}
		encoded, err := json.Marshal(s)
		if err != nil {
			return 0, false
		}
		_, _ = w.Write(encoded)
		return end, true
	case '{':
		i := skipCanonicalJSONSpace(raw, pos+1)
		if i >= len(raw) {
			return 0, false
		}
		if raw[i] == '}' {
			writeStringNoCopy(w, "{}")
			return i + 1, true
		}
		var fields []canonicalJSONObjField
		order := 0
		for {
			keyEnd, keyPlain, valid := scanCanonicalJSONString(raw, i)
			if !valid {
				return 0, false
			}
			var decodedKey, encKey string
			if keyPlain {
				decodedKey = raw[i+1 : keyEnd-1]
				encKey = raw[i:keyEnd]
			} else {
				if err := json.Unmarshal(unsafe.Slice(unsafe.StringData(raw[i:keyEnd]), keyEnd-i), &decodedKey); err != nil {
					return 0, false
				}
				enc, err := json.Marshal(decodedKey)
				if err != nil {
					return 0, false
				}
				encKey = string(enc)
			}
			i = skipCanonicalJSONSpace(raw, keyEnd)
			if i >= len(raw) || raw[i] != ':' {
				return 0, false
			}
			vs, ve, plainStr, valid := scanCanonicalJSONValue(raw, i+1, depth+1, budget)
			if !valid {
				return 0, false
			}
			fields = append(fields, canonicalJSONObjField{
				key:      decodedKey,
				encKey:   encKey,
				valStart: vs,
				valEnd:   ve,
				plainStr: plainStr,
				order:    order,
			})
			order++
			i = skipCanonicalJSONSpace(raw, ve)
			if i >= len(raw) {
				return 0, false
			}
			if raw[i] == '}' {
				i++
				break
			}
			if raw[i] != ',' {
				return 0, false
			}
			i = skipCanonicalJSONSpace(raw, i+1)
		}
		// 按解码后的键名升序排序；若出现同名重复键，直接交由调用方回退到 encoding/json，
		// 避免被覆盖字段中的非法数字或转义绕过严格校验。
		slices.SortFunc(fields, func(a, b canonicalJSONObjField) int {
			if c := cmp.Compare(a.key, b.key); c != 0 {
				return c
			}
			return cmp.Compare(a.order, b.order)
		})
		for idx := 0; idx+1 < len(fields); idx++ {
			if fields[idx].key == fields[idx+1].key {
				return 0, false
			}
		}
		writeStringNoCopy(w, "{")
		for idx, f := range fields {
			if idx > 0 {
				writeStringNoCopy(w, ",")
			}
			writeStringNoCopy(w, f.encKey)
			writeStringNoCopy(w, ":")
			if f.plainStr {
				writeStringNoCopy(w, raw[f.valStart:f.valEnd])
			} else {
				if _, ok := streamCanonicalJSONValue(w, raw, f.valStart, depth+1, budget); !ok {
					return 0, false
				}
			}
		}
		writeStringNoCopy(w, "}")
		return i, true
	case '[':
		i := skipCanonicalJSONSpace(raw, pos+1)
		if i >= len(raw) {
			return 0, false
		}
		writeStringNoCopy(w, "[")
		if raw[i] == ']' {
			writeStringNoCopy(w, "]")
			return i + 1, true
		}
		first := true
		for {
			if !first {
				writeStringNoCopy(w, ",")
			}
			first = false
			ve, valid := streamCanonicalJSONValue(w, raw, i, depth+1, budget)
			if !valid {
				return 0, false
			}
			i = skipCanonicalJSONSpace(raw, ve)
			if i >= len(raw) {
				return 0, false
			}
			if raw[i] == ']' {
				writeStringNoCopy(w, "]")
				return i + 1, true
			}
			if raw[i] != ',' {
				return 0, false
			}
			i = skipCanonicalJSONSpace(raw, i+1)
		}
	case 't':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "true")
		if !valid {
			return 0, false
		}
		writeStringNoCopy(w, "true")
		return end, true
	case 'f':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "false")
		if !valid {
			return 0, false
		}
		writeStringNoCopy(w, "false")
		return end, true
	case 'n':
		end, valid := scanCanonicalJSONLiteral(raw, pos, "null")
		if !valid {
			return 0, false
		}
		writeStringNoCopy(w, "null")
		return end, true
	default:
		if raw[pos] == '-' || (raw[pos] >= '0' && raw[pos] <= '9') {
			end, valid := scanCanonicalJSONNumber(raw, pos)
			if !valid {
				return 0, false
			}
			var num any
			if err := json.Unmarshal(unsafe.Slice(unsafe.StringData(raw[pos:end]), end-pos), &num); err != nil {
				return 0, false
			}
			encoded, err := json.Marshal(num)
			if err != nil {
				return 0, false
			}
			_, _ = w.Write(encoded)
			return end, true
		}
		return 0, false
	}
}

// trimTrailingSpaceWriter 在流式写入哈希器时暂存末尾空白段，仅在后续出现非空白字符时才刷入底层 writer，
// 使流式哈希结果与 strings.TrimSpace(fullSeed) 对齐，且不在内存中拼接整段大字符串。
// 调用方每次 Write 传入完整的 UTF-8 片段，起始前缀已保证不含前导空白。
type trimTrailingSpaceWriter struct {
	dst     io.Writer
	pending []byte
}

func (w *trimTrailingSpaceWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	trimmed := bytes.TrimRightFunc(p, unicode.IsSpace)
	if len(trimmed) == 0 {
		w.pending = append(w.pending, p...)
		return len(p), nil
	}
	if len(w.pending) > 0 {
		if _, err := w.dst.Write(w.pending); err != nil {
			return 0, err
		}
		w.pending = w.pending[:0]
	}
	if _, err := w.dst.Write(trimmed); err != nil {
		return 0, err
	}
	if len(trimmed) < len(p) {
		w.pending = append(w.pending, p[len(trimmed):]...)
	}
	return len(p), nil
}
