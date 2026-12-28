package access

import (
	"encoding/binary"
	"errors"
	"unicode/utf8"
)

// The little CBOR that authenticators write (CTAP2's canonical form): whole
// numbers, byte and text strings, arrays, maps and booleans. Everything has a
// definite length in its shortest form, a key comes once, and nesting and size
// are bounded. Anything else is refused, not skipped.
var errCBOR = errors.New("not the CBOR of an authenticator")

const cborDepth = 8

type cborReader struct {
	data  []byte
	items int
}

func (r *cborReader) head() (kind byte, n uint64, err error) {
	if len(r.data) == 0 {
		return 0, 0, errCBOR
	}
	first := r.data[0]
	r.data = r.data[1:]
	kind, low := first>>5, first&31
	if low < 24 {
		return kind, uint64(low), nil
	}
	size := 0
	switch low {
	case 24:
		size = 1
	case 25:
		size = 2
	case 26:
		size = 4
	case 27:
		size = 8
	default:
		return 0, 0, errCBOR
	}
	if len(r.data) < size {
		return 0, 0, errCBOR
	}
	var wide [8]byte
	copy(wide[8-size:], r.data[:size])
	n = binary.BigEndian.Uint64(wide[:])
	r.data = r.data[size:]
	if size == 1 && n < 24 || size > 1 && n < 1<<(4*size) {
		return 0, 0, errCBOR // a shorter form exists
	}
	return kind, n, nil
}

func (r *cborReader) value(depth int) (any, error) {
	if r.items++; depth > cborDepth || r.items > 256 {
		return nil, errCBOR
	}
	if len(r.data) > 0 && (r.data[0] == 0xf4 || r.data[0] == 0xf5) {
		yes := r.data[0] == 0xf5
		r.data = r.data[1:]
		return yes, nil
	}
	kind, n, err := r.head()
	if err != nil {
		return nil, err
	}
	switch kind {
	case 0, 1:
		if n > 1<<62 {
			return nil, errCBOR
		}
		if kind == 1 {
			return -1 - int64(n), nil
		}
		return int64(n), nil
	case 2, 3:
		if n > uint64(len(r.data)) {
			return nil, errCBOR
		}
		raw := r.data[:n:n]
		r.data = r.data[n:]
		if kind == 2 {
			return raw, nil
		}
		if !utf8.Valid(raw) {
			return nil, errCBOR
		}
		return string(raw), nil
	case 4:
		if n > 64 {
			return nil, errCBOR
		}
		list := make([]any, 0, n)
		for range n {
			one, err := r.value(depth + 1)
			if err != nil {
				return nil, err
			}
			list = append(list, one)
		}
		return list, nil
	case 5:
		if n > 64 {
			return nil, errCBOR
		}
		m := make(map[any]any, n)
		for range n {
			key, err := r.value(depth + 1)
			if err != nil {
				return nil, err
			}
			switch key.(type) {
			case int64, string:
			default:
				return nil, errCBOR
			}
			if _, twice := m[key]; twice {
				return nil, errCBOR
			}
			if m[key], err = r.value(depth + 1); err != nil {
				return nil, err
			}
		}
		return m, nil
	}
	return nil, errCBOR
}

// cborMap reads one map and returns what follows it.
func cborMap(data []byte) (map[any]any, []byte, error) {
	r := cborReader{data: data}
	v, err := r.value(0)
	m, ok := v.(map[any]any)
	if err != nil || !ok {
		return nil, nil, errCBOR
	}
	return m, r.data, nil
}
