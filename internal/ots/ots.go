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
)

// Proof represents a minimal pure-Go OpenTimestamps timestamp file.
type Proof struct {
	Digest [32]byte
	Ops    []byte // raw timestamp tree bytes after initial 32-byte digest
}

// AttestationInfo summarizes Bitcoin blocks and pending calendar URLs found inside Ops.
type AttestationInfo struct {
	Status          string // "none", "pending", "verified"
	BTCBlock        *int64
	PendingCalendar []string
	PendingMsg      [][]byte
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
	r := bytes.NewReader(p.Ops)
	if err := walkOps(r, append([]byte(nil), p.Digest[:]...), &info); err != nil {
		return info, err
	}
	if info.BTCBlock != nil {
		info.Status = "verified"
	} else if len(info.PendingCalendar) > 0 {
		info.Status = "pending"
	}
	return info, nil
}

func walkOps(r *bytes.Reader, curMsg []byte, info *AttestationInfo) error {
	for {
		tag, err := r.ReadByte()
		if err != nil {
			return fmt.Errorf("%w: unexpected EOF in ops", ErrInvalidOTS)
		}
		switch tag {
		case opFork:
			msgCopy := append([]byte(nil), curMsg...)
			if err := walkOps(r, msgCopy, info); err != nil {
				return err
			}
			// Continue loop on the second branch with curMsg.
		case opAttest:
			var attTag [8]byte
			if _, err := io.ReadFull(r, attTag[:]); err != nil {
				return fmt.Errorf("%w: truncated attestation tag", ErrInvalidOTS)
			}
			payloadLen, err := readVarUint(r)
			if err != nil || payloadLen > 1<<20 {
				return fmt.Errorf("%w: invalid attestation payload length", ErrInvalidOTS)
			}
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(r, payload); err != nil {
				return fmt.Errorf("%w: truncated attestation payload", ErrInvalidOTS)
			}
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
							info.PendingCalendar = append(info.PendingCalendar, u)
							info.PendingMsg = append(info.PendingMsg, append([]byte(nil), curMsg...))
						}
					}
				}
			}
			return nil
		case opAppend:
			arg, err := readVarBytes(r)
			if err != nil {
				return err
			}
			curMsg = append(append([]byte(nil), curMsg...), arg...)
		case opPrepend:
			arg, err := readVarBytes(r)
			if err != nil {
				return err
			}
			curMsg = append(append([]byte(nil), arg...), curMsg...)
		case opReverse:
			for i, j := 0, len(curMsg)-1; i < j; i, j = i+1, j-1 {
				curMsg[i], curMsg[j] = curMsg[j], curMsg[i]
			}
		case opHexlify:
			curMsg = []byte(hex.EncodeToString(curMsg))
		case opSHA256:
			sum := sha256.Sum256(curMsg)
			curMsg = sum[:]
		case opSHA1, opRIPEMD, opKeccak:
			// Unknown/unsupported hash transform in lightweight verifier; skip path cleanly without crashing.
			curMsg = append([]byte(nil), curMsg...)
		default:
			return fmt.Errorf("%w: unknown op tag 0x%x", ErrInvalidOTS, tag)
		}
	}
}

// Stamp submits a 32-byte SHA-256 digest to one of calendarURLs via client and returns
// the resulting .ots Proof bytes.
func Stamp(ctx context.Context, client *http.Client, calendarURLs []string, digest [32]byte) (*Proof, []byte, error) {
	if len(calendarURLs) == 0 {
		return nil, nil, errors.New("no OTS calendars configured")
	}
	var lastErr error
	for _, base := range calendarURLs {
		u := strings.TrimRight(strings.TrimSpace(base), "/") + "/digest"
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
		p := &Proof{Digest: digest, Ops: body}
		if _, err := p.Inspect(); err != nil {
			lastErr = err
			continue
		}
		return p, p.Marshal(), nil
	}
	return nil, nil, lastErr
}

// Upgrade queries a pending calendar for a Bitcoin block attestation and splices it into p.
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
	if len(info.PendingCalendar) == 0 || len(info.PendingMsg) == 0 {
		return rawOTS, nil, false, ErrNotUpgradedYet
	}

	for i, cal := range info.PendingCalendar {
		commitHex := hex.EncodeToString(info.PendingMsg[i])
		u := strings.TrimRight(cal, "/") + "/timestamp/" + commitHex
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/vnd.opentimestamps.v1")
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		calOps, rErr := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyOTSBytes)
		_ = resp.Body.Close()
		if rErr != nil || resp.StatusCode != http.StatusOK || len(calOps) == 0 {
			continue
		}
		// Calendar /timestamp/<commitment> returns the op subtree starting from pending msg.
		// Wrap it cleanly as a fork alongside existing ops or direct Bitcoin attestation proof if valid.
		candidate := spliceProofOps(p, calOps)
		cp, err := Parse(candidate)
		if err != nil {
			continue
		}
		cInfo, err := cp.Inspect()
		if err == nil && cInfo.BTCBlock != nil {
			return candidate, cInfo.BTCBlock, true, nil
		}
	}
	return rawOTS, nil, false, ErrNotUpgradedYet
}

func spliceProofOps(p *Proof, calOps []byte) []byte {
	var combined bytes.Buffer
	combined.WriteByte(opFork)
	combined.Write(calOps)
	combined.Write(p.Ops)
	np := &Proof{Digest: p.Digest, Ops: combined.Bytes()}
	return np.Marshal()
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

func readVarBytes(r *bytes.Reader) ([]byte, error) {
	n, err := readVarUint(r)
	if err != nil || n > 1<<20 {
		return nil, ErrInvalidOTS
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func writeVarBytes(b *bytes.Buffer, data []byte) {
	writeVarUint(b, uint64(len(data)))
	b.Write(data)
}

var _ = binary.LittleEndian
