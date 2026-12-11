package traffic

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// GeoSite.dat uses the v2ray protobuf schema:
//
//	GeoSiteList { repeated GeoSite entry = 1 }
//	GeoSite     { string country_code = 1; repeated Domain domain = 2 }
//	Domain      { Type type = 1; string value = 2 }
//
// Type 2 is a root-domain (suffix) rule, type 3 is a full-domain rule and
// type 1 is a regular expression that we intentionally skip: compiling
// thousands of expressions is slower and unnecessary for traffic categories.
const (
	geoSitePlain      = 0
	geoSiteRegex      = 1
	geoSiteRootDomain = 2
	geoSiteFull       = 3
)

func loadGeoSite(path string, wanted map[string][]string) (map[string][]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > 128<<20 {
		return nil, fmt.Errorf("GeoSite.dat 超过 128 MB")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(wanted))
	seen := make(map[string]map[string]bool)
	err = walkProto(raw, func(num, wire int, payload []byte, _ uint64) error {
		if num != 1 || wire != 2 {
			return nil
		}
		code := ""
		var domains []string
		full := map[string]bool{}
		err := walkProto(payload, func(n, w int, value []byte, v uint64) error {
			switch {
			case n == 1 && w == 2:
				code = strings.ToUpper(string(value))
			case n == 2 && w == 2:
				typ := uint64(0)
				domain := ""
				_ = walkProto(value, func(dn, dw int, dv []byte, dvar uint64) error {
					if dn == 1 && dw == 0 {
						typ = dvar
					}
					if dn == 2 && dw == 2 {
						domain = string(dv)
					}
					return nil
				})
				if domain == "" {
					return nil
				}
				switch typ {
				case geoSiteRootDomain:
					domains = append(domains, domain)
				case geoSiteFull:
					domains = append(domains, "="+domain)
					full[domain] = true
				case geoSitePlain:
					// Plain entries are rare; treat a bare hostname as a suffix.
					if !full[domain] {
						domains = append(domains, domain)
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if code == "" {
			return nil
		}
		ids, ok := wanted[code]
		if !ok {
			return nil
		}
		for _, id := range ids {
			bucket := seen[id]
			if bucket == nil {
				bucket = make(map[string]bool)
				seen[id] = bucket
			}
			for _, domain := range domains {
				if len(out[id]) >= maxSiteDomains {
					break
				}
				key := strings.ToLower(strings.TrimPrefix(domain, "="))
				if bucket[key] {
					continue
				}
				bucket[key] = true
				out[id] = append(out[id], domain)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("解析 GeoSite.dat: %w", err)
	}
	return out, nil
}

// walkProto visits every protobuf field in b. Only the length-delimited and
// varint payloads are exposed; fixed32/fixed64 are skipped safely.
func walkProto(b []byte, visit func(num, wire int, payload []byte, value uint64) error) error {
	for len(b) > 0 {
		key, n, ok := protoVarint(b)
		if !ok {
			return errors.New("protobuf varint 截断")
		}
		b = b[n:]
		num := int(key >> 3)
		wire := int(key & 7)
		if num <= 0 {
			return errors.New("protobuf 字段号无效")
		}
		switch wire {
		case 0:
			value, n, ok := protoVarint(b)
			if !ok {
				return errors.New("protobuf varint 截断")
			}
			b = b[n:]
			if err := visit(num, wire, nil, value); err != nil {
				return err
			}
		case 1:
			if len(b) < 8 {
				return errors.New("protobuf fixed64 截断")
			}
			b = b[8:]
		case 2:
			length, n, ok := protoVarint(b)
			if !ok {
				return errors.New("protobuf 长度截断")
			}
			b = b[n:]
			if length > uint64(len(b)) {
				return errors.New("protobuf 长度越界")
			}
			payload := b[:length]
			b = b[length:]
			if err := visit(num, wire, payload, 0); err != nil {
				return err
			}
		case 5:
			if len(b) < 4 {
				return errors.New("protobuf fixed32 截断")
			}
			b = b[4:]
		default:
			return fmt.Errorf("protobuf wire type %d 不支持", wire)
		}
	}
	return nil
}

func protoVarint(b []byte) (uint64, int, bool) {
	var value uint64
	for i := 0; i < len(b) && i < 10; i++ {
		value |= uint64(b[i]&0x7f) << (7 * uint(i))
		if b[i] < 0x80 {
			return value, i + 1, true
		}
	}
	return 0, 0, false
}
