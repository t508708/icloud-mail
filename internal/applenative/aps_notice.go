package applenative

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"

	"howett.net/plist"
)

type apsNoticeDiagnostic struct {
	Length      int
	Format      string
	KeyCount    int
	Fields      []string
	FailedField string
}

func (d apsNoticeDiagnostic) log() {
	if d.FailedField == "unsupported_cmd" {
		return
	}
	slog.Debug("APS_NOTICE", "result", "ignored", "reason", "idms_parse_failed",
		"payload_len", d.Length, "payload_format", d.Format, "key_count", d.KeyCount,
		"field_types", strings.Join(d.Fields, ","), "failed_field", d.FailedField)
}

// Only fixed, known field names and type labels may enter diagnostics.
func apsValueType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case json.Number, uint64, int64, int, float64:
		return "number"
	case []byte:
		return "data"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case bool:
		return "bool"
	default:
		return "other"
	}
}

func apsInteger(v any) (int, bool) {
	var s string
	switch n := v.(type) {
	case json.Number:
		s = string(n)
	case string:
		s = n
	case uint64:
		s = strconv.FormatUint(n, 10)
	case int64:
		s = strconv.FormatInt(n, 10)
	case int:
		return n, true
	default:
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func decodeAPSNotice(data []byte) (APSNotice, apsNoticeDiagnostic) {
	d := apsNoticeDiagnostic{Length: len(data), Format: "other", FailedField: "payload"}
	var n APSNotice
	if len(data) > maxAPSFrame {
		return n, d
	}
	if !bytes.HasPrefix(data, []byte("bplist00")) {
		data = bytes.TrimSpace(data)
		data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	}
	if len(data) == 0 {
		d.Format = "empty"
		return n, d
	}
	var fields map[string]any
	if bytes.HasPrefix(data, []byte("bplist00")) {
		d.Format = "bplist"
		if _, err := plist.Unmarshal(data, &fields); err != nil {
			return n, d
		}
	} else if json.Valid(data) {
		d.Format = "json"
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if decoder.Decode(&fields) != nil {
			return n, d
		}
	} else {
		return n, d
	}
	d.KeyCount = len(fields)
	for _, key := range []string{"cmd", "txnid", "prevtxnid", "adsid", "atxnid", "step", "ec", "pake", "idmsdata", "aps", "akdata"} {
		if v, ok := fields[key]; ok {
			d.Fields = append(d.Fields, key+":"+apsValueType(v))
		}
	}
	d.FailedField = "cmd"
	var ok bool
	if n.Command, ok = apsInteger(fields["cmd"]); !ok {
		return n, d
	}
	readText := func(key string, target *string, limit int, required, numeric, binary bool) bool {
		v := fields[key]
		if v == nil && !required {
			return true
		}
		s, valid := v.(string)
		if !valid && numeric {
			switch v := v.(type) {
			case json.Number:
				s = string(v)
				valid = strings.Trim(s, "0123456789") == "" && s != ""
			case uint64:
				s = strconv.FormatUint(v, 10)
				valid = true
			case int64:
				s = strconv.FormatInt(v, 10)
				valid = v >= 0
			}
		}
		if b, yes := v.([]byte); !valid && binary && yes {
			s = base64.StdEncoding.EncodeToString(b)
			valid = true
		}
		if !valid || len(s) > limit || required && s == "" {
			d.FailedField = key
			return false
		}
		*target = s
		return true
	}
	switch n.Command {
	case 100:
		if !readText("txnid", &n.Transaction, 512, true, true, false) || !readText("adsid", &n.ADSID, 128, true, true, false) {
			return n, d
		}
		if previous, ok := fields["prevtxnid"].(string); ok && len(previous) <= 512 {
			n.Previous = previous
		}
	case 200, 400:
		// Some dismiss notices reuse txnid instead of supplying prevtxnid.
		if !readText("prevtxnid", &n.Previous, 512, false, true, false) {
			return n, d
		}
		if n.Previous == "" && !readText("txnid", &n.Transaction, 512, true, true, false) {
			return n, d
		}
	case 700:
		if _, exists := fields["adsid"]; exists && !readText("adsid", &n.ADSID, 128, false, true, false) {
			return n, d
		}
		if !readText("atxnid", &n.CircleTransaction, 512, false, true, false) ||
			!readText("pake", &n.PAKE, 65536, false, false, true) || !readText("idmsdata", &n.IDMSData, 65536, false, false, true) {
			return n, d
		}
		for _, key := range []string{"step", "ec"} {
			if v := fields[key]; v != nil {
				value, valid := apsInteger(v)
				if !valid {
					d.FailedField = key
					return n, d
				}
				if key == "step" {
					n.CircleStep = value
				} else {
					n.CircleErrorCode = &value
				}
			}
		}
	case 1200:
		if !readText("adsid", &n.ADSID, 128, true, true, false) {
			return n, d
		}
	default:
		d.FailedField = "unsupported_cmd"
		return n, d
	}
	d.FailedField = ""
	return n, d
}
