package quota

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// DevinBase is the Connect-RPC host the Devin client talks to.
const DevinBase = "https://server.codeium.com"

// devinStatusPath is the seat-management call that carries the plan and both quotas.
const devinStatusPath = "/exa.seat_management_pb.SeatManagementService/GetUserStatus"

// DevinReader reads a Devin plan's daily and weekly quota.
//
// Devin answers in protobuf over Connect-RPC rather than JSON, and the two figures it reports are
// already the two windows this app draws: a daily quota and a weekly quota, each with the vendor's
// own reset stamp. Nothing is inferred, which makes this the simplest adapter of the set.
type DevinReader struct {
	Token  func() (string, error)
	Base   string // defaults to DevinBase
	Now    func() time.Time
	Client *http.Client
	// Fingerprint is the device identity the client sends. Empty means derive one from the token.
	Fingerprint string
}

// NewDevinReader reads the Devin connection's stored session token.
func NewDevinReader() *DevinReader {
	return &DevinReader{Token: func() (string, error) {
		return "", errors.New("devin: no credential source")
	}, Base: DevinBase, Now: time.Now}
}

// devinStatus is the parsed reply. Field numbers come from the vendor's own schema and are
// recorded here because the reply is binary: 14 and 15 carry the remaining percentages, 17 and 18
// the unix reset stamps.
type devinStatus struct {
	Email           string `json:"email,omitempty"`
	Plan            string `json:"plan,omitempty"`
	DailyRemaining  int64  `json:"daily_quota_remaining_percent"`
	WeeklyRemaining int64  `json:"weekly_quota_remaining_percent"`
	DailyReset      int64  `json:"daily_quota_reset_at,omitempty"`
	WeeklyReset     int64  `json:"weekly_quota_reset_at,omitempty"`
}

// Windows reports the daily quota as the session and the weekly quota as the week.
func (r *DevinReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("devin: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("devin: %w", err)
	}
	if token == "" {
		return nil, errors.New("devin: the connection has no session token")
	}
	status, err := r.status(token)
	if err != nil {
		return nil, err
	}
	now := r.now()
	windows := make([]Window, 0, 2)
	add := func(kind string, remaining int64, reset int64) {
		if remaining < 0 || remaining > 100 {
			return
		}
		window := Window{
			Provider:   "devin",
			Kind:       kind,
			Used:       roundPercent(float64(100 - remaining)),
			Unit:       UnitPercent,
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		}
		if reset > 0 {
			at := time.Unix(reset, 0).UTC()
			window.ResetsAt = at
		}
		windows = append(windows, window)
	}
	add("daily", status.DailyRemaining, status.DailyReset)
	add("weekly", status.WeeklyRemaining, status.WeeklyReset)
	if len(windows) == 0 {
		return nil, errors.New("devin: the plan reports no allowance")
	}
	return windows, nil
}

func (r *DevinReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *DevinReader) status(token string) (*devinStatus, error) {
	base := r.Base
	if base == "" {
		base = DevinBase
	}
	fingerprint := r.Fingerprint
	if fingerprint == "" {
		fingerprint = devinFingerprint(token)
	}
	body := devinStatusRequest(token, fingerprint)
	req, err := http.NewRequest(http.MethodPost, base+devinStatusPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// The vendor's own client sends the token in both halves of Basic auth, and a request without
	// it answered 401 during development.
	req.Header.Set("Authorization", "Basic "+token+"-"+token)
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", "")
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("devin: status: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("devin: status: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("devin: status %d: %s", resp.StatusCode, truncate(string(raw), 160))
	}
	status, err := parseDevinStatus(raw)
	if err != nil {
		return nil, err
	}
	if encoded, marshalErr := json.Marshal(status); marshalErr == nil {
		debugMu.Lock()
		debugDevin = encoded
		debugMu.Unlock()
	}
	return status, nil
}

// devinFingerprint derives the 732 character device identity the client sends. It is derived from
// the token rather than random so repeated reads of one connection look like one device.
func devinFingerprint(seed string) string {
	const length = 732
	out := make([]byte, 0, length)
	counter := 0
	for len(out) < length {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", seed, counter)))
		out = append(out, hex.EncodeToString(sum[:])...)
		counter++
	}
	return string(out[:length])
}

// devinStatusRequest is the protobuf the client posts: one nested message describing the client and
// the session it is asking about.
func devinStatusRequest(token, fingerprint string) []byte {
	var inner []byte
	appendString := func(num protowire.Number, value string) {
		inner = protowire.AppendTag(inner, num, protowire.BytesType)
		inner = protowire.AppendString(inner, value)
	}
	appendString(1, "chisel")
	appendString(2, "3000.10.21")
	appendString(3, token)
	appendString(4, "en")
	appendString(5, runtime.GOOS)
	appendString(7, "3000.10.21")
	appendString(12, "chisel")
	appendString(31, fingerprint)

	var out []byte
	out = protowire.AppendTag(out, 1, protowire.BytesType)
	return protowire.AppendBytes(out, inner)
}

// parseDevinStatus walks the binary reply. Fields that are not understood are skipped by their wire
// type rather than guessed at, so a schema addition cannot shift the two figures that matter.
func parseDevinStatus(data []byte) (*devinStatus, error) {
	if len(data) == 0 {
		return nil, errors.New("devin: empty reply")
	}
	status := &devinStatus{}
	rem := data
	for len(rem) > 0 {
		num, wireType, n := protowire.ConsumeTag(rem)
		if n < 0 {
			return nil, fmt.Errorf("devin: %w", protowire.ParseError(n))
		}
		rem = rem[n:]
		if num == 1 && wireType == protowire.BytesType {
			inner, m := protowire.ConsumeBytes(rem)
			if m < 0 {
				return nil, fmt.Errorf("devin: %w", protowire.ParseError(m))
			}
			rem = rem[m:]
			parseDevinUserStatus(inner, status)
			continue
		}
		m := protowire.ConsumeFieldValue(num, wireType, rem)
		if m < 0 {
			return nil, fmt.Errorf("devin: %w", protowire.ParseError(m))
		}
		rem = rem[m:]
	}
	return status, nil
}

func parseDevinUserStatus(data []byte, status *devinStatus) {
	rem := data
	for len(rem) > 0 {
		num, wireType, n := protowire.ConsumeTag(rem)
		if n < 0 {
			return
		}
		rem = rem[n:]
		if wireType == protowire.BytesType {
			value, m := protowire.ConsumeBytes(rem)
			if m < 0 {
				return
			}
			rem = rem[m:]
			switch num {
			case 7:
				status.Email = string(value)
			case 13:
				parseDevinPlan(value, status)
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, wireType, rem)
		if m < 0 {
			return
		}
		rem = rem[m:]
	}
}

func parseDevinPlan(data []byte, status *devinStatus) {
	rem := data
	for len(rem) > 0 {
		num, wireType, n := protowire.ConsumeTag(rem)
		if n < 0 {
			return
		}
		rem = rem[n:]
		switch wireType {
		case protowire.BytesType:
			value, m := protowire.ConsumeBytes(rem)
			if m < 0 {
				return
			}
			rem = rem[m:]
			if num == 1 {
				parseDevinPlanName(value, status)
			}
		case protowire.VarintType:
			value, m := protowire.ConsumeVarint(rem)
			if m < 0 {
				return
			}
			rem = rem[m:]
			switch num {
			case 14:
				status.DailyRemaining = int64(value)
			case 15:
				status.WeeklyRemaining = int64(value)
			case 17:
				status.DailyReset = int64(value)
			case 18:
				status.WeeklyReset = int64(value)
			}
		default:
			m := protowire.ConsumeFieldValue(num, wireType, rem)
			if m < 0 {
				return
			}
			rem = rem[m:]
		}
	}
}

func parseDevinPlanName(data []byte, status *devinStatus) {
	rem := data
	for len(rem) > 0 {
		num, wireType, n := protowire.ConsumeTag(rem)
		if n < 0 {
			return
		}
		rem = rem[n:]
		if wireType == protowire.BytesType {
			value, m := protowire.ConsumeBytes(rem)
			if m < 0 {
				return
			}
			rem = rem[m:]
			if num == 1 {
				status.Plan = string(value)
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, wireType, rem)
		if m < 0 {
			return
		}
		rem = rem[m:]
	}
}

// truncate keeps an error body short enough to read in a log line.
func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}
