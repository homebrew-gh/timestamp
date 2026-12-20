package archive

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// MarshalCanonical encodes v as indented UTF-8 JSON with a trailing newline.
func MarshalCanonical(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// EntryFolderName returns <date_sort>_<full_entry_id> as specified in SCHEMA.md §1.
func EntryFolderName(dateSort, entryID string) string {
	return fmt.Sprintf("%s_%s", dateSort, entryID)
}

// VisibilityBucketDir returns the archive subdirectory holding entries of a given
// visibility without trusting folder names during reads.
func VisibilityBucketDir(archiveDir, visibility, ownerUsername string) (string, error) {
	switch visibility {
	case "family", "public":
		return filepath.Join(archiveDir, "family"), nil
	case "private":
		if strings.TrimSpace(ownerUsername) == "" {
			return "", fmt.Errorf("private entry requires owner_username")
		}
		return filepath.Join(archiveDir, "private", ownerUsername), nil
	case "after_death":
		if strings.TrimSpace(ownerUsername) == "" {
			return "", fmt.Errorf("after_death entry requires owner_username")
		}
		return filepath.Join(archiveDir, "legacy", ownerUsername), nil
	default:
		return "", fmt.Errorf("unsupported visibility %q", visibility)
	}
}

// EntryManifest represents canonical stamped entry.json (SCHEMA.md §2).
type EntryManifest struct {
	SchemaVersion         int               `json:"schema_version"`
	ID                    string            `json:"id"`
	ArchiveID             string            `json:"archive_id"`
	Revision              RevisionInfo      `json:"revision"`
	Type                  string            `json:"type"`
	Provenance            string            `json:"provenance"`
	OwnerUsername         string            `json:"owner_username"`
	AuthorEntityID        *string           `json:"author_entity_id"`
	Visibility            string            `json:"visibility"`
	SharedFrom            *SharedFrom       `json:"shared_from"`
	Unlock                UnlockInfo        `json:"unlock"`
	Encryption            *EncryptionInfo   `json:"encryption"`
	Times                 TimesInfo         `json:"times"`
	Title                 *string           `json:"title"`
	Body                  *string           `json:"body"`
	BodyFormat            *string           `json:"body_format,omitempty"`        // SCHEMA §11.8: absent = plain text, "html" = rich text v1
	HiddenFromAgents      json.RawMessage   `json:"hidden_from_agents,omitempty"` // SCHEMA §12.5: written only as true; kept as read so an odd value survives
	Caption               *string           `json:"caption"`
	Location              LocationInfo      `json:"location"`
	Tags                  []string          `json:"tags"`
	EntityIDs             []string          `json:"entity_ids"`
	SharedEventID         *string           `json:"shared_event_id"`
	Links                 []RecordLink      `json:"links"`
	Sources               []SourceRef       `json:"sources"`
	Media                 []MediaManifest   `json:"media"`
	TranscriptCorrections map[string]string `json:"transcript_corrections"`
	ExternalID            *string           `json:"external_id"`
	Extensions            map[string]any    `json:"extensions"`
}

type RevisionInfo struct {
	Version           int     `json:"version"`
	PrevSHA256        *string `json:"prev_sha256"`
	CreatedUTC        string  `json:"created_utc"`
	CreatedByUsername string  `json:"created_by_username"`
	DraftedBy         *string `json:"drafted_by"`
}

type SharedFrom struct {
	EntryID string `json:"entry_id"`
	SHA256  string `json:"sha256"`
}

type UnlockInfo struct {
	AtUTC *string `json:"at_utc"`
}

type EncryptionInfo struct {
	Mode           string `json:"mode"`
	PayloadRelpath string `json:"payload_relpath"`
	PayloadSHA256  string `json:"payload_sha256"`
}

type TimesInfo struct {
	RecordedUTC      string    `json:"recorded_utc"`
	RecordedTimezone string    `json:"recorded_timezone"`
	DateAbout        DateAbout `json:"date_about"`
}

type DateAbout struct {
	DateSort     string  `json:"date_sort"`
	DateStart    string  `json:"date_start"`
	DateEnd      string  `json:"date_end"`
	Precision    string  `json:"precision"`
	Timezone     string  `json:"timezone"`
	DisplayLabel *string `json:"display_label"`
}

type LocationInfo struct {
	Label *string  `json:"label"`
	Lat   *float64 `json:"lat"`
	Lon   *float64 `json:"lon"`
}

type RecordLink struct {
	Ref      string `json:"ref"`
	Relation string `json:"relation"`
}

type SourceRef struct {
	URL        *string `json:"url"`
	ArchiveURL *string `json:"archive_url"`
	Citation   string  `json:"citation"`
	Note       *string `json:"note"`
}

type MediaManifest struct {
	ID              string   `json:"id"`
	Role            string   `json:"role"`
	Origin          string   `json:"origin"`
	ExternalRef     *string  `json:"external_ref"`
	OriginalRelpath *string  `json:"original_relpath"`
	Mime            string   `json:"mime"`
	Bytes           int64    `json:"bytes"`
	SHA256          string   `json:"sha256"`
	DurationSec     *float64 `json:"duration_sec"`
	Width           *int     `json:"width"`
	Height          *int     `json:"height"`
	CaptureNote     *string  `json:"capture_note"`
}

// EntryState represents derived, rewritable entry.state.json (SCHEMA.md §3).
type EntryState struct {
	EntryID                  string                `json:"entry_id"`
	ForRevision              int                   `json:"for_revision"`
	AllowRemoteTranscription *bool                 `json:"allow_remote_transcription,omitempty"`
	Media                    map[string]MediaState `json:"media"`
	OTS                      OTSState              `json:"ots"`
	WorldPins                []WorldPin            `json:"world_pins"`
	DeletedUTC               *string               `json:"deleted_utc,omitempty"`
}

type MediaProbe struct {
	DurationSec *float64 `json:"duration_sec,omitempty"`
	Width       *int     `json:"width,omitempty"`
	Height      *int     `json:"height,omitempty"`
}

type MediaState struct {
	ProxyRelpath     *string         `json:"proxy_relpath"`
	Thumb400Relpath  *string         `json:"thumb_400_relpath"`
	Thumb1080Relpath *string         `json:"thumb_1080_relpath"`
	Probe            *MediaProbe     `json:"probe,omitempty"`
	Transcript       TranscriptState `json:"transcript"`
}

type TranscriptState struct {
	Status             string  `json:"status"`
	Model              *string `json:"model"`
	WordsRelpath       *string `json:"words_relpath"`
	VTTRelpath         *string `json:"vtt_relpath"`
	Text               *string `json:"text,omitempty"`
	Language           *string `json:"language,omitempty"`
	SuppliedByUsername *string `json:"supplied_by_username,omitempty"`
	SuppliedUTC        *string `json:"supplied_utc,omitempty"`
}

type OTSState struct {
	Status        string  `json:"status"`
	StampedSHA256 string  `json:"stamped_sha256"`
	ProofRelpath  *string `json:"proof_relpath"`
	BTCBlock      *int64  `json:"btc_block"`
	VerifiedUTC   *string `json:"verified_utc"`
}

type WorldPin struct {
	WorldItemID      string `json:"world_item_id"`
	UTCDate          string `json:"utc_date"`
	PinnedByUsername string `json:"pinned_by_username"`
	PinnedUTC        string `json:"pinned_utc"`
}

// ArchiveManifest represents archive.json (SCHEMA.md §1, §4).
type ArchiveManifest struct {
	ID                       string                 `json:"id"`
	Slug                     string                 `json:"slug"`
	Title                    string                 `json:"title"`
	Kind                     string                 `json:"kind"`
	WorldContextEnabled      bool                   `json:"world_context_enabled"`
	AllowRemoteTranscription bool                   `json:"allow_remote_transcription,omitempty"`
	CreatedUTC               string                 `json:"created_utc"`
	Members                  []ArchiveMember        `json:"members"`
	WorldAdapters            []WorldAdapterManifest `json:"world_adapters"`
}

type ArchiveMember struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

type WorldAdapterManifest struct {
	Adapter    string         `json:"adapter"`
	Enabled    bool           `json:"enabled"`
	ConfigJSON map[string]any `json:"config"`
}

// EntitiesFile represents entities.json (archive-wide) or private/<username>/entities.json.
type EntitiesFile struct {
	Entities     []EntityManifest      `json:"entities"`
	EntityLinks  []EntityLinkManifest  `json:"entity_links"`
	SameAs       []EntitySameAsPair    `json:"entity_same_as"`
	SharedEvents []SharedEventManifest `json:"shared_events"`
}

type FuzzyDate struct {
	Sort      *string `json:"date_sort"`
	Start     *string `json:"date_start"`
	End       *string `json:"date_end"`
	Precision *string `json:"precision"`
	Label     *string `json:"display_label"`
}

type EntityManifest struct {
	ID                string         `json:"id"`
	Kind              string         `json:"kind"`
	Visibility        string         `json:"visibility"`
	OwnerUsername     *string        `json:"owner_username"`
	Name              string         `json:"name"`
	ShortName         *string        `json:"short_name"`
	Birth             *FuzzyDate     `json:"birth"`
	Death             *FuzzyDate     `json:"death"`
	LinkedUsername    *string        `json:"linked_username"`
	NostrPubkey       *string        `json:"nostr_pubkey"`
	Notes             *string        `json:"notes"`
	ExternalID        *string        `json:"external_id"`
	Extensions        map[string]any `json:"extensions"`
	Links             []RecordLink   `json:"links"`
	CreatedByUsername *string        `json:"created_by_username"`
	DraftedBy         *string        `json:"drafted_by"`
	CreatedUTC        string         `json:"created_utc"`
	// Color is the person's colour (SCHEMA §11.6). Omitted when the file has none.
	Color *EntityColor `json:"color,omitempty"`
}

// EntityColor keeps an entity's "color" exactly as it was found on disk, so a
// value TimeStamp doesn't understand never makes entities.json unreadable and
// is written back byte-for-byte (rule 4). Hex says what the index stores.
type EntityColor struct{ raw json.RawMessage }

// NewEntityColor returns the colour for a validated lowercase "#rrggbb".
func NewEntityColor(hex string) *EntityColor {
	b, _ := json.Marshal(hex)
	return &EntityColor{raw: b}
}

func (c EntityColor) MarshalJSON() ([]byte, error) {
	if len(c.raw) == 0 {
		return []byte("null"), nil
	}
	return c.raw, nil
}

func (c *EntityColor) UnmarshalJSON(b []byte) error {
	c.raw = append(json.RawMessage(nil), b...)
	return nil
}

// Hex is the lowercased colour when the stored value is a "#rrggbb" string, else nil.
func (c *EntityColor) Hex() *string {
	if c == nil || len(c.raw) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(c.raw, &s); err != nil {
		return nil
	}
	h, ok := NormalizeEntityColor(s)
	if !ok {
		return nil
	}
	return &h
}

// NormalizeEntityColor accepts "#rrggbb" in either case and returns it lowercase.
func NormalizeEntityColor(s string) (string, bool) {
	if len(s) != 7 || s[0] != '#' {
		return "", false
	}
	for _, r := range s[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

type EntityLinkManifest struct {
	ID           string  `json:"id"`
	FromEntityID string  `json:"from_entity_id"`
	ToEntityID   string  `json:"to_entity_id"`
	Relation     string  `json:"relation"`
	StartDate    *string `json:"start_date"`
	EndDate      *string `json:"end_date"`
	Notes        *string `json:"notes"`
}

type EntitySameAsPair struct {
	EntityID       string `json:"entity_id"`
	SameAsEntityID string `json:"same_as_entity_id"`
}

type SharedEventManifest struct {
	ID                string       `json:"id"`
	Visibility        string       `json:"visibility"`
	OwnerUsername     *string      `json:"owner_username"`
	Title             string       `json:"title"`
	DateSort          string       `json:"date_sort"`
	DateStart         string       `json:"date_start"`
	DateEnd           string       `json:"date_end"`
	DatePrecision     string       `json:"date_precision"`
	Summary           *string      `json:"summary"`
	Links             []RecordLink `json:"links"`
	CreatedByUsername *string      `json:"created_by_username"`
	DraftedBy         *string      `json:"drafted_by"`
}

// LegacyFile represents legacy.json (SCHEMA.md §4, §6).
type LegacyFile struct {
	Configs  []LegacyConfigManifest  `json:"configs"`
	Requests []LegacyRequestManifest `json:"requests"`
}

type LegacyConfigManifest struct {
	Username            string   `json:"username"`
	VetoWindowDays      int      `json:"veto_window_days"`
	RequiredApprovals   int      `json:"required_approvals"`
	ReleaseToVisibility string   `json:"release_to_visibility"`
	StewardUsernames    []string `json:"steward_usernames"`
	UpdatedUTC          string   `json:"updated_utc"`
}

type LegacyRequestManifest struct {
	ID                  string                   `json:"id"`
	TargetUsername      string                   `json:"target_username"`
	RequestedByUsername string                   `json:"requested_by_username"`
	Status              string                   `json:"status"`
	Round               int                      `json:"round"`
	VetoWindowEndsUTC   *string                  `json:"veto_window_ends_utc"`
	PausedUTC           *string                  `json:"paused_utc"`
	PauseReason         *string                  `json:"pause_reason"`
	RemainingVetoSec    *int64                   `json:"remaining_veto_sec"`
	VetoedUTC           *string                  `json:"vetoed_utc"`
	ReleasedUTC         *string                  `json:"released_utc"`
	CreatedUTC          string                   `json:"created_utc"`
	Approvals           []LegacyApprovalManifest `json:"approvals"`
}

type LegacyApprovalManifest struct {
	Round           int    `json:"round"`
	StewardUsername string `json:"steward_username"`
	ApprovedUTC     string `json:"approved_utc"`
}

// WorldDayFile represents archives/<slug>/world/<YYYY>/<YYYY-MM-DD>.json.
type WorldDayFile struct {
	// UTCDate is the captured day. Despite its name it is a day in Timezone;
	// a file without Timezone is a UTC day (PHASE4_PROPOSALS.md P4-1).
	UTCDate    string              `json:"utc_date"`
	Timezone   string              `json:"timezone,omitempty"`
	UpdatedUTC string              `json:"updated_utc"`
	Items      []WorldItemManifest `json:"items"`
}

type WorldItemManifest struct {
	ID          string         `json:"id"`
	ItemTime    *string        `json:"item_time"`
	Adapter     string         `json:"adapter"`
	Edition     *string        `json:"edition"`
	Topic       string         `json:"topic"`
	Headline    string         `json:"headline"`
	Summary     *string        `json:"summary"`
	AIGenerated bool           `json:"ai_generated"`
	SourceName  string         `json:"source_name"`
	SourceURL   *string        `json:"source_url"`
	ArchiveURL  *string        `json:"archive_url"`
	Provenance  map[string]any `json:"provenance"`
}

// AgentHidden reports whether the entry is hidden from agents (SCHEMA §12.5)
// and whether the stored value was one TimeStamp understands. Absent, null
// and false mean not hidden; true means hidden; anything else is unknown and
// fails closed (hidden).
func (m EntryManifest) AgentHidden() (hidden, known bool) {
	switch strings.TrimSpace(string(m.HiddenFromAgents)) {
	case "", "null", "false":
		return false, true
	case "true":
		return true, true
	}
	return true, false
}

// AgentHiddenTrue is the stored form of hidden_from_agents when set.
var AgentHiddenTrue = json.RawMessage("true")
