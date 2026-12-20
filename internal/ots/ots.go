package ots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/outbound"
)

// Standard OpenTimestamps binary header & op tags.
var (
	HeaderMagic       = []byte("\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94")
	PendingTag        = []byte{0x83, 0xdf, 0xe3, 0x0d, 0x2e, 0xf9, 0x0c, 0x8e}
	BitcoinTag        = []byte{0x05, 0x88, 0x96, 0x0d, 0x73, 0xd7, 0x19, 0x01}
	ErrInvalidOTS     = errors.New("invalid OTS proof")
	ErrNotUpgradedYet = errors.New("OTS attestation not yet anchored in Bitcoin")
)

const (
	VersionByte = byte(0x01)
	HashSHA256  = byte(0x08)

	opFork    = byte(0xff)
	opAttest  = byte(0x00)
	opAppend  = byte(0xf0)
	opPrepend = byte(0xf1)
	opReverse = byte(0xf2)
	opHexlify = byte(0xf3)
	opSHA1    = byte(0x02)
	opRIPEMD  = byte(0x03)
	opSHA256  = byte(0x08)
	opKeccak  = byte(0x67)

	maxOTSDepth    = 64
	maxOTSMsgBytes = 4096
)

// Proof represents a minimal pure-Go OpenTimestamps timestamp file.
type Proof struct {
	Digest [32]byte
	Ops    []byte // raw timestamp tree bytes after initial 32-byte digest
}

// PendingLoc records the location and commitment of one PendingAttestation inside Proof.Ops.
type PendingLoc struct {
	Calendar   string
	Msg        []byte
	Start      int
	End        int
	InForkHead bool
}

// AttestationInfo summarizes Bitcoin blocks and pending calendar URLs found inside Ops.
type AttestationInfo struct {
	Status          string // "none", "pending", "verified"
	BTCBlock        *int64
	PendingCalendar []string
	PendingMsg      [][]byte
	PendingLocs     []PendingLoc
}

// Parse decodes a binary .ots file.
func Parse(raw []byte) (*Proof, error) {
	if !bytes.HasPrefix(raw, HeaderMagic) {
		return nil, fmt.Errorf("%w: bad magic header", ErrInvalidOTS)
	}
	r := bytes.NewReader(raw[len(HeaderMagic):])
	ver, err := readVarUint(r)
	if err != nil || ver != uint64(VersionByte) {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidOTS, ver)
	}
	hashOp, err := r.ReadByte()
	if err != nil || hashOp != HashSHA256 {
		return nil, fmt.Errorf("%w: unsupported hash op 0x%x", ErrInvalidOTS, hashOp)
	}
	var dig [32]byte
	if _, err := io.ReadFull(r, dig[:]); err != nil {
		return nil, fmt.Errorf("%w: truncated digest", ErrInvalidOTS)
	}
	ops, err := io.ReadAll(r)
	if err != nil || len(ops) == 0 {
		return nil, fmt.Errorf("%w: missing timestamp tree", ErrInvalidOTS)
	}
	return &Proof{Digest: dig, Ops: ops}, nil
}

// Marshal encodes Proof back into canonical .ots bytes.
func (p *Proof) Marshal() []byte {
	var b bytes.Buffer
	b.Write(HeaderMagic)
	writeVarUint(&b, uint64(VersionByte))
	b.WriteByte(HashSHA256)
	b.Write(p.Digest[:])
	b.Write(p.Ops)
	return b.Bytes()
}

// Inspect walks the timestamp op tree and extracts any pending calendars and verified BTC heights.
func (p *Proof) Inspect() (AttestationInfo, error) {
	info := AttestationInfo{Status: "none"}
	if p == nil || len(p.Ops) == 0 {
		return info, ErrInvalidOTS
	}
	pos := 0
	if err := walkOpsSlice(p.Ops, &pos, false, 0, append([]byte(nil), p.Digest[:]...), &info); err != nil {
		return info, err
	}
	if pos != len(p.Ops) {
		return info, fmt.Errorf("%w: trailing bytes in ops", ErrInvalidOTS)
	}
	if info.BTCBlock != nil {
		info.Status = "verified"
	} else if len(info.PendingCalendar) > 0 {
		info.Status = "pending"
	}
	return info, nil
}

func walkOpsSlice(ops []byte, pos *int, inForkHead bool, depth int, curMsg []byte, info *AttestationInfo) error {
	for {
		if *pos >= len(ops) {
			return fmt.Errorf("%w: unexpected EOF in ops", ErrInvalidOTS)
		}
		tagStart := *pos
		tag := ops[*pos]
		*pos++
		switch tag {
		case opFork:
			if depth >= maxOTSDepth {
				return fmt.Errorf("%w: fork depth exceeded", ErrInvalidOTS)
			}
			msgCopy := append([]byte(nil), curMsg...)
			if err := walkOpsSlice(ops, pos, true, depth+1, msgCopy, info); err != nil {
				return err
			}
			// Continue loop on the remaining branch with curMsg (not a fork head).
			inForkHead = false
		case opAttest:
			if *pos+8 > len(ops) {
				return fmt.Errorf("%w: truncated attestation tag", ErrInvalidOTS)
			}
			var attTag [8]byte
			copy(attTag[:], ops[*pos:*pos+8])
			*pos += 8
			payloadLen, err := readVarUintAt(ops, pos)
			if err != nil || payloadLen > 1<<20 || uint64(len(ops)-*pos) < payloadLen {
				return fmt.Errorf("%w: invalid attestation payload length", ErrInvalidOTS)
			}
			payload := ops[*pos : *pos+int(payloadLen)]
			*pos += int(payloadLen)
			attEnd := *pos
			if bytes.Equal(attTag[:], BitcoinTag) {
				pr := bytes.NewReader(payload)
				height, err := readVarUint(pr)
				if err == nil {
					h := int64(height)
					if info.BTCBlock == nil || h < *info.BTCBlock {
						info.BTCBlock = &h
					}
				}
			} else if bytes.Equal(attTag[:], PendingTag) {
				pr := bytes.NewReader(payload)
				uriLen, err := readVarUint(pr)
				if err == nil && uriLen <= uint64(pr.Len()) {
					uriBytes := make([]byte, uriLen)
					if _, err := io.ReadFull(pr, uriBytes); err == nil {
						u := strings.TrimSpace(string(uriBytes))
						if u != "" {
							msgCopy := append([]byte(nil), curMsg...)
							info.PendingCalendar = append(info.PendingCalendar, u)
							info.PendingMsg = append(info.PendingMsg, msgCopy)
							info.PendingLocs = append(info.PendingLocs, PendingLoc{
								Calendar:   u,
								Msg:        msgCopy,
								Start:      tagStart,
								End:        attEnd,
								InForkHead: inForkHead,
							})
						}
					}
				}
			}
			return nil
		case opAppend:
			arg, err := readVarBytesAt(ops, pos)
			if err != nil {
				return err
			}
			if len(curMsg)+len(arg) > maxOTSMsgBytes {
				return fmt.Errorf("%w: op message too large", ErrInvalidOTS)
			}
			curMsg = append(append([]byte(nil), curMsg...), arg...)
			inForkHead = false
		case opPrepend:
			arg, err := readVarBytesAt(ops, pos)
			if err != nil {
				return err
			}
			if len(curMsg)+len(arg) > maxOTSMsgBytes {
				return fmt.Errorf("%w: op message too large", ErrInvalidOTS)
			}
			curMsg = append(append([]byte(nil), arg...), curMsg...)
			inForkHead = false
		case opReverse:
			for i, j := 0, len(curMsg)-1; i < j; i, j = i+1, j-1 {
				curMsg[i], curMsg[j] = curMsg[j], curMsg[i]
			}
			inForkHead = false
		case opHexlify:
			if len(curMsg)*2 > maxOTSMsgBytes {
				return fmt.Errorf("%w: op message too large", ErrInvalidOTS)
			}
			curMsg = []byte(hex.EncodeToString(curMsg))
			inForkHead = false
		case opSHA256:
			sum := sha256.Sum256(curMsg)
			curMsg = sum[:]
			inForkHead = false
		case opSHA1, opRIPEMD, opKeccak:
			// Unknown/unsupported hash transform in lightweight verifier; skip path cleanly without crashing.
			curMsg = append([]byte(nil), curMsg...)
			inForkHead = false
		default:
			return fmt.Errorf("%w: unknown op tag 0x%x", ErrInvalidOTS, tag)
		}
	}
}

// Stamp submits a 32-byte SHA-256 digest to every calendar in calendarURLs via client and
// merges all valid calendar responses into a single forked .ots Proof (SCHEMA.md §10.9).
func Stamp(ctx context.Context, client *http.Client, calendarURLs []string, digest [32]byte) (*Proof, []byte, error) {
	if len(calendarURLs) == 0 {
		return nil, nil, errors.New("no OTS calendars configured")
	}
	var validOps [][]byte
	var lastErr error
	for _, rawBase := range calendarURLs {
		base := strings.TrimRight(strings.TrimSpace(rawBase), "/")
		if base == "" {
			continue
		}
		if !strings.Contains(base, "://") {
			base = "https://" + base
		}
		u := base + "/digest"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(digest[:]))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/vnd.opentimestamps.v1")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rErr := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyOTSBytes)
		_ = resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 || len(body) == 0 {
			lastErr = fmt.Errorf("calendar %s returned status %d", base, resp.StatusCode)
			continue
		}
		candidate := &Proof{Digest: digest, Ops: body}
		if _, err := candidate.Inspect(); err != nil {
			lastErr = err
			continue
		}
		validOps = append(validOps, body)
	}
	if len(validOps) == 0 {
		if lastErr == nil {
			lastErr = errors.New("no OTS calendars configured")
		}
		return nil, nil, lastErr
	}
	mergedOps, err := mergeOpTrees(validOps)
	if err != nil {
		return nil, nil, err
	}
	p := &Proof{Digest: digest, Ops: mergedOps}
	if _, err := p.Inspect(); err != nil {
		return nil, nil, err
	}
	return p, p.Marshal(), nil
}

// Upgrade queries every pending calendar for a Bitcoin block attestation and splices the
// first valid Bitcoin attestation into p. Returns ErrNotUpgradedYet when pending calendars
// report not-yet-anchored (HTTP 404).
func Upgrade(ctx context.Context, client *http.Client, rawOTS []byte) ([]byte, *int64, bool, error) {
	p, err := Parse(rawOTS)
	if err != nil {
		return nil, nil, false, err
	}
	info, err := p.Inspect()
	if err != nil {
		return nil, nil, false, err
	}
	if info.BTCBlock != nil {
		return rawOTS, info.BTCBlock, false, nil
	}
	if len(info.PendingLocs) == 0 {
		return rawOTS, nil, false, ErrNotUpgradedYet
	}

	gotNotYet := false
	var lastErr error
	for _, loc := range info.PendingLocs {
		base, err := cleanCalendarBaseURL(loc.Calendar)
		if err != nil {
			lastErr = err
			continue
		}
		commitHex := hex.EncodeToString(loc.Msg)
		u := base + "/timestamp/" + commitHex
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/vnd.opentimestamps.v1")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		calOps, rErr := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyOTSBytes)
		_ = resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			gotNotYet = true
			continue
		}
		if resp.StatusCode != http.StatusOK || len(calOps) == 0 {
			lastErr = fmt.Errorf("calendar %s /timestamp returned status %d", loc.Calendar, resp.StatusCode)
			continue
		}
		// Splice calOps cleanly at this pending attestation node without breaking prefix ops or creating 0xff 0xff.
		candidate, sErr := splicePendingAt(p, loc, calOps)
		if sErr != nil {
			lastErr = sErr
			continue
		}
		cp, err := Parse(candidate)
		if err != nil {
			lastErr = err
			continue
		}
		cInfo, err := cp.Inspect()
		if err == nil && cInfo.BTCBlock != nil {
			return candidate, cInfo.BTCBlock, true, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if gotNotYet {
		return rawOTS, nil, false, ErrNotUpgradedYet
	}
	if lastErr != nil {
		return rawOTS, nil, false, lastErr
	}
	return rawOTS, nil, false, ErrNotUpgradedYet
}

func splicePendingAt(p *Proof, loc PendingLoc, calOps []byte) ([]byte, error) {
	branches, err := splitRootBranches(calOps)
	if err != nil {
		return nil, err
	}
	origAtt := p.Ops[loc.Start:loc.End]
	var repl bytes.Buffer
	if loc.InForkHead {
		repl.Write(branches[0])
		for _, b := range branches[1:] {
			repl.WriteByte(opFork)
			repl.Write(b)
		}
		repl.WriteByte(opFork)
		repl.Write(origAtt)
	} else {
		for _, b := range branches {
			repl.WriteByte(opFork)
			repl.Write(b)
		}
		repl.Write(origAtt)
	}
	var newOps bytes.Buffer
	newOps.Write(p.Ops[:loc.Start])
	newOps.Write(repl.Bytes())
	newOps.Write(p.Ops[loc.End:])
	np := &Proof{Digest: p.Digest, Ops: newOps.Bytes()}
	return np.Marshal(), nil
}

func mergeOpTrees(trees [][]byte) ([]byte, error) {
	var allBranches [][]byte
	for _, t := range trees {
		branches, err := splitRootBranches(t)
		if err != nil {
			return nil, err
		}
		allBranches = append(allBranches, branches...)
	}
	if len(allBranches) == 0 {
		return nil, ErrInvalidOTS
	}
	if len(allBranches) == 1 {
		return append([]byte(nil), allBranches[0]...), nil
	}
	var buf bytes.Buffer
	for i := 0; i < len(allBranches)-1; i++ {
		buf.WriteByte(opFork)
		buf.Write(allBranches[i])
	}
	buf.Write(allBranches[len(allBranches)-1])
	return buf.Bytes(), nil
}

func cleanCalendarBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: invalid calendar url", ErrInvalidOTS)
	}
	sc := strings.ToLower(u.Scheme)
	if (sc != "http" && sc != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: invalid calendar url", ErrInvalidOTS)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: invalid calendar url", ErrInvalidOTS)
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func splitRootBranches(ops []byte) ([][]byte, error) {
	if len(ops) == 0 {
		return nil, ErrInvalidOTS
	}
	pos := 0
	var branches [][]byte
	for pos < len(ops) && ops[pos] == opFork {
		pos++
		bStart := pos
		if err := skipOneBranch(ops, &pos, 1); err != nil {
			return nil, err
		}
		branches = append(branches, ops[bStart:pos])
	}
	if pos >= len(ops) {
		return nil, ErrInvalidOTS
	}
	bStart := pos
	if err := skipOneBranch(ops, &pos, 0); err != nil {
		return nil, err
	}
	branches = append(branches, ops[bStart:pos])
	if pos != len(ops) {
		return nil, fmt.Errorf("%w: trailing bytes in ops", ErrInvalidOTS)
	}
	return branches, nil
}

func skipOneBranch(ops []byte, pos *int, depth int) error {
	for {
		if *pos >= len(ops) {
			return fmt.Errorf("%w: unexpected EOF in ops", ErrInvalidOTS)
		}
		tag := ops[*pos]
		*pos++
		switch tag {
		case opFork:
			if depth >= maxOTSDepth {
				return fmt.Errorf("%w: fork depth exceeded", ErrInvalidOTS)
			}
			if err := skipOneBranch(ops, pos, depth+1); err != nil {
				return err
			}
		case opAttest:
			if *pos+8 > len(ops) {
				return fmt.Errorf("%w: truncated attestation tag", ErrInvalidOTS)
			}
			*pos += 8
			payloadLen, err := readVarUintAt(ops, pos)
			if err != nil || payloadLen > 1<<20 || uint64(len(ops)-*pos) < payloadLen {
				return fmt.Errorf("%w: invalid attestation payload length", ErrInvalidOTS)
			}
			*pos += int(payloadLen)
			return nil
		case opAppend, opPrepend:
			n, err := readVarUintAt(ops, pos)
			if err != nil || n > 1<<20 || uint64(len(ops)-*pos) < n {
				return ErrInvalidOTS
			}
			*pos += int(n)
		case opReverse, opHexlify, opSHA256, opSHA1, opRIPEMD, opKeccak:
		default:
			return fmt.Errorf("%w: unknown op tag 0x%x", ErrInvalidOTS, tag)
		}
	}
}

// BuildTestPendingProof builds a valid binary .ots proof with a pending attestation (for tests).
func BuildTestPendingProof(digest [32]byte, calendarURL string) []byte {
	var att bytes.Buffer
	att.WriteByte(opAttest)
	att.Write(PendingTag)
	var uri bytes.Buffer
	writeVarBytes(&uri, []byte(calendarURL))
	writeVarBytes(&att, uri.Bytes())
	p := &Proof{Digest: digest, Ops: att.Bytes()}
	return p.Marshal()
}

// BuildTestBitcoinAttestation builds a calendar /timestamp response proving block height.
func BuildTestBitcoinAttestation(height uint64) []byte {
	var payload bytes.Buffer
	writeVarUint(&payload, height)
	var att bytes.Buffer
	att.WriteByte(opAttest)
	att.Write(BitcoinTag)
	writeVarBytes(&att, payload.Bytes())
	return att.Bytes()
}

func readVarUint(r *bytes.Reader) (uint64, error) {
	var v uint64
	var shift uint
	for {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << shift
		if (b & 0x80) == 0 {
			return v, nil
		}
		shift += 7
		if shift > 63 {
			return 0, ErrInvalidOTS
		}
	}
}

func writeVarUint(b *bytes.Buffer, v uint64) {
	for {
		cur := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b.WriteByte(cur | 0x80)
		} else {
			b.WriteByte(cur)
			return
		}
	}
}

func readVarUintAt(b []byte, pos *int) (uint64, error) {
	var v uint64
	var shift uint
	for {
		if *pos >= len(b) {
			return 0, io.EOF
		}
		cur := b[*pos]
		*pos++
		v |= uint64(cur&0x7f) << shift
		if (cur & 0x80) == 0 {
			return v, nil
		}
		shift += 7
		if shift > 63 {
			return 0, ErrInvalidOTS
		}
	}
}

func readVarBytesAt(b []byte, pos *int) ([]byte, error) {
	n, err := readVarUintAt(b, pos)
	if err != nil || n > 1<<20 || uint64(len(b)-*pos) < n {
		return nil, ErrInvalidOTS
	}
	buf := make([]byte, n)
	copy(buf, b[*pos:*pos+int(n)])
	*pos += int(n)
	return buf, nil
}

func writeVarBytes(b *bytes.Buffer, data []byte) {
	writeVarUint(b, uint64(len(data)))
	b.Write(data)
}

var _ = binary.LittleEndian
