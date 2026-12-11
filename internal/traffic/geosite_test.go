package traffic

import (
	"os"
	"sort"
	"testing"
)

type geoDomain struct {
	typ   int
	value string
}

func writeGeoSite(t *testing.T, path string, entries map[string][]geoDomain) {
	t.Helper()
	codes := make([]string, 0, len(entries))
	for code := range entries {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	var list []byte
	for _, code := range codes {
		entry := protoBytesField(1, []byte(code))
		for _, domain := range entries[code] {
			message := append(protoVarintField(1, uint64(domain.typ)), protoBytesField(2, []byte(domain.value))...)
			entry = append(entry, protoBytesField(2, message)...)
		}
		list = append(list, protoBytesField(1, entry)...)
	}
	if err := os.WriteFile(path, list, 0o600); err != nil {
		t.Fatal(err)
	}
}

func protoBytesField(num int, payload []byte) []byte {
	out := appendProtoVarint(nil, uint64(num<<3|2))
	out = appendProtoVarint(out, uint64(len(payload)))
	return append(out, payload...)
}

func protoVarintField(num int, value uint64) []byte {
	out := appendProtoVarint(nil, uint64(num<<3))
	return appendProtoVarint(out, value)
}

func appendProtoVarint(dst []byte, value uint64) []byte {
	for value >= 0x80 {
		dst = append(dst, byte(value)|0x80)
		value >>= 7
	}
	return append(dst, byte(value))
}
