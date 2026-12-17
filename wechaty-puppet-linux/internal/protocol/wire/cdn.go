package wire

import (
	"encoding/binary"
	"errors"
	"net"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// CDNLocation holds the routing location fields returned by CGI 379 safe CDN tables.
type CDNLocation struct {
	Province uint32
	City     uint32
	ISP      uint32
}

// CDNConfig is one validated native CDN bootstrap reply. AuthKey is secret.
type CDNConfig struct {
	Version       uint32
	UIN           uint32
	ClientVersion uint32
	ClientOSType  string
	AuthKey       []byte
	ServerIPs     []string
	FrontID       uint32
	Location      *CDNLocation
}

// LargeCDNRoute selects which safe C2C routing predicate to match in CGI 379.
type LargeCDNRoute uint8

const (
	// LargeCDNUpload matches large-file upload routing (biz=1, app=1, filetype=7, op=1).
	LargeCDNUpload LargeCDNRoute = iota + 1
	// LargeCDNDownload matches large-file download routing (biz=1, app=1, filetype=7, op=2).
	LargeCDNDownload
	// LargeCDNVideoDownload matches large-video download routing (biz=1, app=1, filetype=4, op=2).
	LargeCDNVideoDownload
)

// CDNConfigRequest builds the CGI 379 getcdndns request.
func CDNConfigRequest(profile *DeviceProfile, uin uint32) ([]byte, error) {
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(protobuf.Bytes(1, base))
}

// DecodeCDNConfig validates one CGI 379 reply against the account identity.
func DecodeCDNConfig(input []byte, accountUIN uint32, clientVersion int32, clientOSType string) (CDNConfig, error) {
	if len(input) > 512*1024 {
		return CDNConfig{}, errors.New("CDN bootstrap too large")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return CDNConfig{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return CDNConfig{}, err
	}
	if err := checkCode("cdn_bootstrap", code); err != nil {
		return CDNConfig{}, err
	}
	groupRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		return CDNConfig{}, err
	}
	group, err := protobuf.Decode(groupRaw)
	if err != nil {
		return CDNConfig{}, err
	}
	version, err := cdnUint32(group, 1)
	if err != nil {
		return CDNConfig{}, err
	}
	uin, err := protobuf.Scalar(group, 2)
	if err != nil || uin != uint64(accountUIN) {
		return CDNConfig{}, errors.New("CDN account identity mismatch")
	}
	authRaw, err := protobuf.Data(group, 8)
	if err != nil {
		return CDNConfig{}, err
	}
	authKey, err := protobuf.Unbuffer(authRaw)
	if err != nil || len(authKey) == 0 || len(authKey) > 65536 {
		return CDNConfig{}, errors.New("invalid CDN auth key")
	}
	var serverIPs []string
	for _, field := range group {
		if field.Number != 6 {
			continue
		}
		if field.Value.Type != protobuf.BytesValue {
			return CDNConfig{}, errors.New("invalid CDN endpoint")
		}
		record, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return CDNConfig{}, err
		}
		raw, err := protobuf.Data(record, 1)
		if err != nil {
			return CDNConfig{}, err
		}
		ip := net.ParseIP(string(raw))
		if ip == nil || ip.To4() == nil || !cdnPublicIPv4(ip.To4()) {
			return CDNConfig{}, errors.New("CDN endpoint is not public IPv4")
		}
		serverIPs = append(serverIPs, ip.String())
	}
	if len(serverIPs) == 0 || len(serverIPs) > 32 ||
		clientOSType == "" || len(clientOSType) > 1024 {
		return CDNConfig{}, errors.New("invalid CDN config")
	}
	return CDNConfig{
		Version:       version,
		UIN:           accountUIN,
		ClientVersion: uint32(clientVersion),
		ClientOSType:  clientOSType,
		AuthKey:       append([]byte(nil), authKey...),
		ServerIPs:     serverIPs,
	}, nil
}

// DecodeLargeCDNConfig decodes the safe C2C routing table (field 6 + field 7)
// from an authenticated CGI 379 reply, matching upstream large_cdn_config.rs.
func DecodeLargeCDNConfig(input []byte, accountUIN uint32, clientVersion int32, clientOSType string, route LargeCDNRoute) (CDNConfig, error) {
	normal, err := DecodeCDNConfig(input, accountUIN, clientVersion, clientOSType)
	if err != nil {
		return CDNConfig{}, err
	}
	response, err := protobuf.Decode(input)
	if err != nil {
		return CDNConfig{}, err
	}
	safeRaw, err := protobuf.Data(response, 7)
	if err != nil {
		return CDNConfig{}, err
	}
	safe, err := protobuf.Decode(safeRaw)
	if err != nil {
		return CDNConfig{}, err
	}
	version, err := cdnWireUint32(safe, 1)
	if err != nil {
		return CDNConfig{}, err
	}
	safeUIN, err := cdnWireUint32(safe, 2)
	if err != nil || safeUIN == 0 || version != normal.Version {
		return CDNConfig{}, errors.New("invalid safe CDN identity")
	}
	safeAuthRaw, err := protobuf.Data(safe, 8)
	if err != nil {
		return CDNConfig{}, err
	}
	safeAuth, err := protobuf.Unbuffer(safeAuthRaw)
	if err != nil || len(safeAuth) == 0 || len(safeAuth) > 65536 {
		return CDNConfig{}, errors.New("invalid safe CDN auth key")
	}

	var wantFileType, wantOp uint32
	switch route {
	case LargeCDNUpload:
		wantFileType, wantOp = 7, 1
	case LargeCDNDownload:
		wantFileType, wantOp = 7, 2
	case LargeCDNVideoDownload:
		wantFileType, wantOp = 4, 2
	default:
		return CDNConfig{}, errors.New("invalid large CDN route")
	}

	tableBufRaw, err := protobuf.Data(response, 6)
	if err != nil {
		return CDNConfig{}, err
	}
	tableRaw, err := protobuf.Unbuffer(tableBufRaw)
	if err != nil || len(tableRaw) > 256*1024 {
		return CDNConfig{}, errors.New("CDN routing table too large")
	}
	table, err := protobuf.Decode(tableRaw)
	if err != nil {
		return CDNConfig{}, err
	}
	tableVer, err := cdnWireUint32(table, 1)
	if err != nil {
		return CDNConfig{}, err
	}
	tableUIN, err := cdnWireUint32(table, 2)
	if err != nil || tableVer != version || tableUIN != safeUIN {
		return CDNConfig{}, errors.New("CDN routing identity mismatch")
	}
	province, err := cdnOptionalWireUint32(table, 3)
	if err != nil {
		return CDNConfig{}, err
	}
	city, err := cdnOptionalWireUint32(table, 4)
	if err != nil {
		return CDNConfig{}, err
	}
	isp, err := cdnOptionalWireUint32(table, 5)
	if err != nil {
		return CDNConfig{}, err
	}
	loc := CDNLocation{Province: province, City: city, ISP: isp}

	var (
		hasSelected bool
		bestSeq     int32
		bestProID   uint32
		ambiguous   bool
		ruleCount   int
	)
	for _, f := range table {
		if f.Number != 8 {
			continue
		}
		ruleCount++
		if ruleCount > 512 || f.Value.Type != protobuf.BytesValue {
			return CDNConfig{}, errors.New("invalid CDN routing rule")
		}
		ruleFields, err := protobuf.Decode(f.Value.Bytes)
		if err != nil {
			return CDNConfig{}, err
		}
		for _, rf := range ruleFields {
			if rf.Number < 1 || rf.Number > 6 {
				return CDNConfig{}, errors.New("unsupported CDN routing predicate")
			}
		}
		seqRaw, err := cdnWireUint32(ruleFields, 1)
		if err != nil {
			return CDNConfig{}, err
		}
		biz, err := cdnWireUint32(ruleFields, 2)
		if err != nil {
			return CDNConfig{}, err
		}
		app, err := cdnWireUint32(ruleFields, 3)
		if err != nil {
			return CDNConfig{}, err
		}
		fileType, err := cdnWireUint32(ruleFields, 4)
		if err != nil {
			return CDNConfig{}, err
		}
		op, err := cdnWireUint32(ruleFields, 5)
		if err != nil {
			return CDNConfig{}, err
		}
		proID, err := cdnWireUint32(ruleFields, 6)
		if err != nil || proID == 0 {
			return CDNConfig{}, errors.New("invalid CDN routing target")
		}
		if (biz != 0 && biz != 1) || (app != 0 && app != 1) ||
			(fileType != 0 && fileType != wantFileType) || (op != 0 && op != wantOp) {
			continue
		}
		seq := int32(seqRaw)
		if !hasSelected || seq < bestSeq {
			hasSelected = true
			bestSeq = seq
			bestProID = proID
			ambiguous = false
		} else if seq == bestSeq {
			ambiguous = true
		}
	}
	if !hasSelected {
		return CDNConfig{}, errors.New("no large-file CDN route")
	}
	if ambiguous {
		return CDNConfig{}, errors.New("ambiguous CDN routing priority")
	}

	seenIDs := make(map[uint32]bool)
	configCount := 0
	for _, f := range table {
		if f.Number != 7 {
			continue
		}
		configCount++
		if configCount > 64 || f.Value.Type != protobuf.BytesValue {
			return CDNConfig{}, errors.New("invalid CDN config entry")
		}
		cfgFields, err := protobuf.Decode(f.Value.Bytes)
		if err != nil {
			return CDNConfig{}, err
		}
		id, err := cdnWireUint32(cfgFields, 1)
		if err != nil || id == 0 || seenIDs[id] {
			return CDNConfig{}, errors.New("ambiguous CDN config ID")
		}
		seenIDs[id] = true
		if id != bestProID {
			continue
		}
		frontID, err := cdnWireUint32(cfgFields, 2)
		if err != nil || frontID == 0 {
			return CDNConfig{}, errors.New("missing CDN front ID")
		}
		authKey, err := protobuf.Data(cfgFields, 8)
		if err != nil || len(authKey) == 0 || len(authKey) > 65536 {
			return CDNConfig{}, errors.New("invalid CDN route auth key")
		}
		var ips []string
		seenIP := make(map[string]bool)
		for _, cf := range cfgFields {
			if cf.Number != 3 {
				continue
			}
			if len(ips) >= 32 || cf.Value.Type != protobuf.VarintValue {
				return CDNConfig{}, errors.New("invalid CDN endpoint")
			}
			raw32, err := wireUint32Value(cf.Value.Varint)
			if err != nil {
				return CDNConfig{}, errors.New("invalid CDN endpoint")
			}
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], raw32)
			ip := net.IPv4(b[0], b[1], b[2], b[3])
			if !cdnPublicIPv4(ip) {
				return CDNConfig{}, errors.New("CDN endpoint is not public IPv4")
			}
			s := ip.String()
			if seenIP[s] {
				return CDNConfig{}, errors.New("duplicate CDN endpoint")
			}
			seenIP[s] = true
			ips = append(ips, s)
		}
		if len(ips) == 0 {
			return CDNConfig{}, errors.New("missing CDN endpoints")
		}
		ports, err := cdnRepeatedUint64(cfgFields, 7)
		if err != nil || len(ports) > 16 {
			return CDNConfig{}, errors.New("invalid CDN ports")
		}
		has443 := false
		for _, p := range ports {
			if p < 1 || p > 65535 {
				return CDNConfig{}, errors.New("invalid CDN port")
			}
			if p == 443 {
				has443 = true
			}
		}
		if !has443 {
			return CDNConfig{}, errors.New("CDN route does not advertise port 443")
		}
		return CDNConfig{
			Version:       version,
			UIN:           safeUIN,
			ClientVersion: uint32(clientVersion),
			ClientOSType:  clientOSType,
			AuthKey:       append([]byte(nil), authKey...),
			ServerIPs:     ips,
			FrontID:       frontID,
			Location:      &loc,
		}, nil
	}
	return CDNConfig{}, errors.New("CDN routing target is missing")
}

func cdnUint32(fields []protobuf.Field, number uint32) (uint32, error) {
	value, err := protobuf.Scalar(fields, number)
	if err != nil || value > 1<<32-1 {
		return 0, errors.New("invalid CDN number")
	}
	return uint32(value), nil
}

func wireUint32Value(v uint64) (uint32, error) {
	signed := int32(uint32(v))
	if v <= 0xffffffff || (signed < 0 && v == uint64(int64(signed))) {
		return uint32(v), nil
	}
	return 0, errors.New("invalid wire uint32")
}

func cdnWireUint32(fields []protobuf.Field, number uint32) (uint32, error) {
	value, err := protobuf.Scalar(fields, number)
	if err != nil {
		return 0, errors.New("invalid CDN number")
	}
	return wireUint32Value(value)
}

func cdnOptionalWireUint32(fields []protobuf.Field, number uint32) (uint32, error) {
	value, ok, err := protobuf.OptionalScalar(fields, number)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}
	return wireUint32Value(value)
}

func cdnRepeatedUint64(fields []protobuf.Field, number uint32) ([]uint64, error) {
	var out []uint64
	for _, f := range fields {
		if f.Number != number {
			continue
		}
		switch f.Value.Type {
		case protobuf.VarintValue:
			out = append(out, f.Value.Varint)
		case protobuf.BytesValue:
			offset := 0
			for offset < len(f.Value.Bytes) {
				v, err := protobuf.ReadVarint(f.Value.Bytes, &offset)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
		default:
			return nil, errors.New("invalid CDN integer list")
		}
	}
	return out, nil
}

func cdnPublicIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	a, b, c := v4[0], v4[1], v4[2]
	nonPublic := a == 0 ||
		a == 10 ||
		a == 127 ||
		a >= 224 ||
		(a == 100 && b >= 64 && b <= 127) ||
		(a == 169 && b == 254) ||
		(a == 172 && b >= 16 && b <= 31) ||
		(a == 192 && (b == 0 || b == 168 || (b == 2 && c == 0) || (b == 88 && c == 99))) ||
		(a == 198 && (b == 18 || b == 19 || (b == 51 && c == 100))) ||
		(a == 203 && b == 0 && c == 113)
	return !nonPublic
}
