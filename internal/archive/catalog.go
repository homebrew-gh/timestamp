package archive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DecodeJSONUseNumber unmarshals raw JSON bytes preserving 64-bit integer
// precision inside any/interface{} maps.
func DecodeJSONUseNumber(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}

// ReadArchiveManifest reads <archiveDir>/archive.json cleanly.
func ReadArchiveManifest(archiveDir string) (ArchiveManifest, error) {
	var m ArchiveManifest
	raw, err := os.ReadFile(filepath.Join(archiveDir, "archive.json"))
	if err != nil {
		return m, err
	}
	if err := DecodeJSONUseNumber(raw, &m); err != nil {
		return m, err
	}
	return m, nil
}

// CheckArchiveManifestWritable verifies archive.json parses cleanly before accepting mutations (SCHEMA.md §6).
func CheckArchiveManifestWritable(archiveDir string) error {
	raw, err := os.ReadFile(filepath.Join(archiveDir, "archive.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: archive.json", ErrReadOnlyCatalog)
	}
	var m ArchiveManifest
	if pc, _ := ParseCatalogJSON(raw, &m); pc != ParseCaseValid {
		return fmt.Errorf("%w: archive.json", ErrReadOnlyCatalog)
	}
	return nil
}

// UpdateArchiveMemberOnDisk performs a disk-canonical read-modify-write of
// archive.json to upsert a member without overwriting unrelated adapters or members.
func UpdateArchiveMemberOnDisk(locker *EntryLocker, archiveDir, username, role string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	path := filepath.Join(archiveDir, "archive.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m ArchiveManifest
	if pc, _ := ParseCatalogJSON(raw, &m); pc != ParseCaseValid {
		return fmt.Errorf("%w: archive.json", ErrReadOnlyCatalog)
	}
	var curRaw map[string]any
	_ = DecodeJSONUseNumber(raw, &curRaw)

	updated := false
	for i := range m.Members {
		if m.Members[i].Username == username {
			m.Members[i].Role = role
			updated = true
			break
		}
	}
	if !updated {
		m.Members = append(m.Members, ArchiveMember{Username: username, Role: role})
	}
	out, err := mergeStructOverRaw(curRaw, m, nil, nil, map[string][]string{
		"members":        {"username"},
		"world_adapters": {"adapter"},
	})
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
}

// UpdateArchiveAdaptersPreservingUnknown writes world_adapters to archive.json while
// retaining unknown fields at top-level and inside kept adapters/members.
func UpdateArchiveAdaptersPreservingUnknown(archiveDir string, adapters []WorldAdapterManifest) error {
	path := filepath.Join(archiveDir, "archive.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m ArchiveManifest
	if pc, _ := ParseCatalogJSON(raw, &m); pc != ParseCaseValid {
		return fmt.Errorf("%w: archive.json", ErrReadOnlyCatalog)
	}
	var curRaw map[string]any
	_ = DecodeJSONUseNumber(raw, &curRaw)

	m.WorldAdapters = adapters
	if m.WorldAdapters == nil {
		m.WorldAdapters = []WorldAdapterManifest{}
	}
	out, err := mergeStructOverRaw(curRaw, m, nil, nil, map[string][]string{
		"members":        {"username"},
		"world_adapters": {"adapter"},
	})
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
}

func readEntitiesFile(path string) (EntitiesFile, error) {
	ef, _, err := readEntitiesFileWithRaw(path)
	return ef, err
}

func readEntitiesFileWithRaw(path string) (EntitiesFile, map[string]any, error) {
	empty := EntitiesFile{
		Entities:     []EntityManifest{},
		EntityLinks:  []EntityLinkManifest{},
		SameAs:       []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{},
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil, nil
	}
	if err != nil {
		return empty, nil, err
	}
	if pc, _ := ParseCatalogJSON(raw, &empty); pc != ParseCaseValid {
		return empty, nil, fmt.Errorf("%w: entities.json", ErrReadOnlyCatalog)
	}
	var curRaw map[string]any
	_ = DecodeJSONUseNumber(raw, &curRaw)
	if empty.Entities == nil {
		empty.Entities = []EntityManifest{}
	}
	if empty.EntityLinks == nil {
		empty.EntityLinks = []EntityLinkManifest{}
	}
	if empty.SameAs == nil {
		empty.SameAs = []EntitySameAsPair{}
	}
	if empty.SharedEvents == nil {
		empty.SharedEvents = []SharedEventManifest{}
	}
	return empty, curRaw, nil
}

func writeEntitiesFilePreservingUnknown(path string, curRaw map[string]any, ef EntitiesFile) error {
	out, err := mergeStructOverRawWithNested(curRaw, ef, nil, nil, map[string][]string{
		"entities":       {"id"},
		"entity_links":   {"id"},
		"entity_same_as": {"entity_id+same_as_entity_id"},
		"shared_events":  {"id"},
	}, map[string]nestedArrayMergeSpec{
		"entities": {
			exactNumKeys:  map[string]bool{"extensions": true},
			arrayItemKeys: map[string][]string{"links": {"ref+relation", "ref"}},
		},
		"shared_events": {
			arrayItemKeys: map[string][]string{"links": {"ref+relation", "ref"}},
		},
	})
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
}

func entitiesFilePath(archiveDir, visibility, ownerUsername string) string {
	if visibility == "private" && ownerUsername != "" {
		return filepath.Join(archiveDir, "private", ownerUsername, "entities.json")
	}
	return filepath.Join(archiveDir, "entities.json")
}

// AddEntityOnDisk appends ent directly to archive-wide entities.json or
// private/<owner>/entities.json via read-modify-write, preserving all existing
// entities, entity_links, same_as pairs, and shared_events on disk.
func AddEntityOnDisk(locker *EntryLocker, archiveDir string, ent EntityManifest) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	owner := ""
	if ent.OwnerUsername != nil {
		owner = *ent.OwnerUsername
	}
	path := entitiesFilePath(archiveDir, ent.Visibility, owner)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	if ent.Extensions == nil {
		ent.Extensions = map[string]any{}
	}
	if ent.Links == nil {
		ent.Links = []RecordLink{}
	}
	ef.Entities = append(ef.Entities, ent)
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// AddEntityLinkOnDisk writes el into private/<owner>/entities.json when
// privateOwner is non-empty, or archive-wide entities.json otherwise.
func AddEntityLinkOnDisk(locker *EntryLocker, archiveDir, privateOwner string, el EntityLinkManifest) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	vis := "archive"
	if privateOwner != "" {
		vis = "private"
	}
	path := entitiesFilePath(archiveDir, vis, privateOwner)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	ef.EntityLinks = append(ef.EntityLinks, el)
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// AddSharedEventOnDisk appends ev directly to entities.json or private/<owner>/entities.json.
func AddSharedEventOnDisk(locker *EntryLocker, archiveDir string, ev SharedEventManifest) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	owner := ""
	if ev.OwnerUsername != nil {
		owner = *ev.OwnerUsername
	}
	path := entitiesFilePath(archiveDir, ev.Visibility, owner)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	if ev.Links == nil {
		ev.Links = []RecordLink{}
	}
	ef.SharedEvents = append(ef.SharedEvents, ev)
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// RemoveEntityOnDisk removes entityID from its visibility entities file (rollback on DB failure).
func RemoveEntityOnDisk(locker *EntryLocker, archiveDir, visibility, ownerUsername, entityID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	path := entitiesFilePath(archiveDir, visibility, ownerUsername)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	kept := ef.Entities[:0]
	for _, ent := range ef.Entities {
		if ent.ID != entityID {
			kept = append(kept, ent)
		}
	}
	ef.Entities = kept
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// RemoveEntityLinkOnDisk removes linkID from its visibility entities file (rollback on DB failure).
func RemoveEntityLinkOnDisk(locker *EntryLocker, archiveDir, privateOwner, linkID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	vis := "archive"
	if privateOwner != "" {
		vis = "private"
	}
	path := entitiesFilePath(archiveDir, vis, privateOwner)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	kept := ef.EntityLinks[:0]
	for _, ln := range ef.EntityLinks {
		if ln.ID != linkID {
			kept = append(kept, ln)
		}
	}
	ef.EntityLinks = kept
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// RemoveSharedEventOnDisk removes eventID from its visibility entities file (rollback on DB failure).
func RemoveSharedEventOnDisk(locker *EntryLocker, archiveDir, visibility, ownerUsername, eventID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	path := entitiesFilePath(archiveDir, visibility, ownerUsername)
	ef, curRaw, err := readEntitiesFileWithRaw(path)
	if err != nil {
		return err
	}
	kept := ef.SharedEvents[:0]
	for _, ev := range ef.SharedEvents {
		if ev.ID != eventID {
			kept = append(kept, ev)
		}
	}
	ef.SharedEvents = kept
	return writeEntitiesFilePreservingUnknown(path, curRaw, ef)
}

// PromoteEntityOnDisk moves ONLY entityID from private/<owner>/entities.json into
// <archiveDir>/entities.json; entity links created while private remain in
// private/<owner>/entities.json until promoted explicitly (INVARIANTS rule 11 / R4-P3).
func PromoteEntityOnDisk(locker *EntryLocker, archiveDir, ownerUsername, entityID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	privPath := entitiesFilePath(archiveDir, "private", ownerUsername)
	archPath := entitiesFilePath(archiveDir, "archive", "")

	privEF, privRawMap, err := readEntitiesFileWithRaw(privPath)
	if err != nil {
		return err
	}
	archEF, archRawMap, err := readEntitiesFileWithRaw(archPath)
	if err != nil {
		return err
	}

	var promoted *EntityManifest
	keptEnts := make([]EntityManifest, 0, len(privEF.Entities))
	for _, ent := range privEF.Entities {
		if ent.ID == entityID {
			copyEnt := ent
			copyEnt.Visibility = "archive"
			promoted = &copyEnt
		} else {
			keptEnts = append(keptEnts, ent)
		}
	}
	if promoted == nil {
		return fmt.Errorf("%w: private entity %s", ErrNotFound, entityID)
	}
	privEF.Entities = keptEnts
	archEF.Entities = append(archEF.Entities, *promoted)
	archRawMap = carryPromotedRawArrayItem(archRawMap, privRawMap, "entities", entityID)

	if err := writeEntitiesFilePreservingUnknown(archPath, archRawMap, archEF); err != nil {
		return err
	}
	return writeEntitiesFilePreservingUnknown(privPath, privRawMap, privEF)
}

// PromoteEntityLinkOnDisk moves a single entity_link from private/<owner>/entities.json
// into <archiveDir>/entities.json (INVARIANTS rule 11 / R4-P3).
func PromoteEntityLinkOnDisk(locker *EntryLocker, archiveDir, ownerUsername, linkID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	privPath := entitiesFilePath(archiveDir, "private", ownerUsername)
	archPath := entitiesFilePath(archiveDir, "archive", "")

	privEF, privRawMap, err := readEntitiesFileWithRaw(privPath)
	if err != nil {
		return err
	}
	archEF, archRawMap, err := readEntitiesFileWithRaw(archPath)
	if err != nil {
		return err
	}

	var promoted *EntityLinkManifest
	keptLinks := make([]EntityLinkManifest, 0, len(privEF.EntityLinks))
	for _, el := range privEF.EntityLinks {
		if el.ID == linkID {
			copyEl := el
			promoted = &copyEl
		} else {
			keptLinks = append(keptLinks, el)
		}
	}
	if promoted == nil {
		return fmt.Errorf("%w: private entity_link %s", ErrNotFound, linkID)
	}
	privEF.EntityLinks = keptLinks
	archEF.EntityLinks = append(archEF.EntityLinks, *promoted)
	archRawMap = carryPromotedRawArrayItem(archRawMap, privRawMap, "entity_links", linkID)

	if err := writeEntitiesFilePreservingUnknown(archPath, archRawMap, archEF); err != nil {
		return err
	}
	return writeEntitiesFilePreservingUnknown(privPath, privRawMap, privEF)
}

// PromoteSharedEventOnDisk moves eventID from private/<owner>/entities.json into
// <archiveDir>/entities.json, always rewriting private/<owner>/entities.json even
// when empty (Must-Fix #7).
func PromoteSharedEventOnDisk(locker *EntryLocker, archiveDir, ownerUsername, eventID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	privPath := entitiesFilePath(archiveDir, "private", ownerUsername)
	archPath := entitiesFilePath(archiveDir, "archive", "")

	privEF, privRawMap, err := readEntitiesFileWithRaw(privPath)
	if err != nil {
		return err
	}
	archEF, archRawMap, err := readEntitiesFileWithRaw(archPath)
	if err != nil {
		return err
	}

	var promoted *SharedEventManifest
	keptEvs := make([]SharedEventManifest, 0, len(privEF.SharedEvents))
	for _, ev := range privEF.SharedEvents {
		if ev.ID == eventID {
			copyEv := ev
			copyEv.Visibility = "archive"
			promoted = &copyEv
		} else {
			keptEvs = append(keptEvs, ev)
		}
	}
	if promoted == nil {
		return fmt.Errorf("%w: private shared event %s", ErrNotFound, eventID)
	}
	privEF.SharedEvents = keptEvs
	archEF.SharedEvents = append(archEF.SharedEvents, *promoted)
	archRawMap = carryPromotedRawArrayItem(archRawMap, privRawMap, "shared_events", eventID)

	if err := writeEntitiesFilePreservingUnknown(archPath, archRawMap, archEF); err != nil {
		return err
	}
	return writeEntitiesFilePreservingUnknown(privPath, privRawMap, privEF)
}

func carryPromotedRawArrayItem(archRaw, privRaw map[string]any, field, id string) map[string]any {
	if privRaw == nil {
		return archRaw
	}
	pArr, ok := privRaw[field].([]any)
	if !ok {
		return archRaw
	}
	for _, item := range pArr {
		m, ok := item.(map[string]any)
		if ok && m["id"] == id {
			if archRaw == nil {
				archRaw = map[string]any{}
			}
			aArr, _ := archRaw[field].([]any)
			archRaw[field] = append(aArr, cloneJSONValue(m))
			break
		}
	}
	return archRaw
}

// DeduplicatePromotedCatalogOnDisk resolves mid-promote crash leftovers where an
// entity or shared event appears in both archive-wide entities.json and a user's
// private entities.json: archive-wide wins and the stale private copy is pruned (C8).
func DeduplicatePromotedCatalogOnDisk(locker *EntryLocker, archiveDir string) ([]string, error) {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	archPath := entitiesFilePath(archiveDir, "archive", "")
	archEF, _, err := readEntitiesFileWithRaw(archPath)
	if err != nil {
		return nil, err
	}
	archEnts := make(map[string]bool, len(archEF.Entities))
	for _, e := range archEF.Entities {
		archEnts[e.ID] = true
	}
	archEvs := make(map[string]bool, len(archEF.SharedEvents))
	for _, ev := range archEF.SharedEvents {
		archEvs[ev.ID] = true
	}
	archLinks := make(map[string]bool, len(archEF.EntityLinks))
	for _, el := range archEF.EntityLinks {
		archLinks[el.ID] = true
	}

	var warnings []string
	privRoot := filepath.Join(archiveDir, "private")
	privUsers, err := os.ReadDir(privRoot)
	if err != nil {
		return nil, nil
	}
	for _, pu := range privUsers {
		if !pu.IsDir() {
			continue
		}
		privPath := filepath.Join(privRoot, pu.Name(), "entities.json")
		privEF, privRaw, rErr := readEntitiesFileWithRaw(privPath)
		if rErr != nil || (len(privEF.Entities) == 0 && len(privEF.SharedEvents) == 0 && len(privEF.EntityLinks) == 0) {
			continue
		}
		changed := false
		keptEnts := make([]EntityManifest, 0, len(privEF.Entities))
		for _, e := range privEF.Entities {
			if archEnts[e.ID] {
				changed = true
				warnings = append(warnings, fmt.Sprintf("pruned mid-promote duplicate entity %s from private/%s/entities.json", e.ID, pu.Name()))
				continue
			}
			keptEnts = append(keptEnts, e)
		}
		keptEvs := make([]SharedEventManifest, 0, len(privEF.SharedEvents))
		for _, ev := range privEF.SharedEvents {
			if archEvs[ev.ID] {
				changed = true
				warnings = append(warnings, fmt.Sprintf("pruned mid-promote duplicate shared_event %s from private/%s/entities.json", ev.ID, pu.Name()))
				continue
			}
			keptEvs = append(keptEvs, ev)
		}
		keptLinks := make([]EntityLinkManifest, 0, len(privEF.EntityLinks))
		for _, el := range privEF.EntityLinks {
			if archLinks[el.ID] {
				changed = true
				warnings = append(warnings, fmt.Sprintf("pruned mid-promote duplicate entity_link %s from private/%s/entities.json", el.ID, pu.Name()))
				continue
			}
			keptLinks = append(keptLinks, el)
		}
		if changed {
			privEF.Entities = keptEnts
			privEF.SharedEvents = keptEvs
			privEF.EntityLinks = keptLinks
			if wErr := writeEntitiesFilePreservingUnknown(privPath, privRaw, privEF); wErr != nil {
				return warnings, wErr
			}
		}
	}
	return warnings, nil
}

// SetEntityFieldOnDisk sets one top-level field of one entity in its
// entities.json (archive-wide, or private/<owner>/ when visibility is
// "private"), leaving every other byte of meaning in the file as it was
// (rule 4). value nil writes JSON null. It returns an undo that puts the
// field back exactly as it was, absent included, for the caller to run if
// its index update fails. Callers already holding LockArchive pass a nil locker.
func SetEntityFieldOnDisk(locker *EntryLocker, archiveDir, visibility, ownerUsername, entityID, field string, value any) (undo func() error, err error) {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	path := entitiesFilePath(archiveDir, visibility, ownerUsername)
	set := func(apply func(m map[string]any)) error {
		_, curRaw, err := readEntitiesFileWithRaw(path)
		if err != nil {
			return err
		}
		arr, _ := curRaw["entities"].([]any)
		for _, it := range arr {
			if m, ok := it.(map[string]any); ok && m["id"] == entityID {
				apply(m)
				out, err := MarshalCanonical(curRaw)
				if err != nil {
					return err
				}
				return WriteFileAtomic(path, out, 0o644)
			}
		}
		return fmt.Errorf("%w: entity %s", ErrNotFound, entityID)
	}
	var old any
	var had bool
	if err := set(func(m map[string]any) {
		old, had = m[field]
		m[field] = value
	}); err != nil {
		return nil, err
	}
	return func() error {
		return set(func(m map[string]any) {
			if had {
				m[field] = old
			} else {
				delete(m, field)
			}
		})
	}, nil
}

// EntityFieldOnDisk reads one top-level field of one entity from its
// entities.json, as written (present reports whether the key exists at all).
// Callers hold LockArchive.
func EntityFieldOnDisk(archiveDir, visibility, ownerUsername, entityID, field string) (value any, present bool, err error) {
	_, raw, err := readEntitiesFileWithRaw(entitiesFilePath(archiveDir, visibility, ownerUsername))
	if err != nil {
		return nil, false, err
	}
	arr, _ := raw["entities"].([]any)
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok && m["id"] == entityID {
			v, ok := m[field]
			return v, ok, nil
		}
	}
	return nil, false, fmt.Errorf("%w: entity %s", ErrNotFound, entityID)
}

// CatalogRecordOnDisk returns one record of list ("entities" or
// "shared_events") from its entities.json exactly as written, numbers kept as
// json.Number. Callers hold LockArchive.
func CatalogRecordOnDisk(archiveDir, visibility, ownerUsername, list, id string) (map[string]any, error) {
	_, raw, err := readEntitiesFileWithRaw(entitiesFilePath(archiveDir, visibility, ownerUsername))
	if err != nil {
		return nil, err
	}
	arr, _ := raw[list].([]any)
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok && m["id"] == id {
			return m, nil
		}
	}
	return nil, fmt.Errorf("%w: %s %s", ErrNotFound, list, id)
}

// SetCatalogFieldsOnDisk sets top-level fields of one record of list
// ("entities" or "shared_events") in its entities.json, leaving every other
// byte of meaning in the file as it was, unknown fields at every depth
// included (rule 4). A nil value writes JSON null. Values are written as their
// JSON encoding. It returns an undo that puts each field back exactly as it
// was, absent included, for the caller to run if its index update fails, so a
// rollback touches only this request's change. Callers already holding
// LockArchive pass a nil locker.
func SetCatalogFieldsOnDisk(locker *EntryLocker, archiveDir, visibility, ownerUsername, list, id string, fields map[string]any) (undo func() error, err error) {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	if list != "entities" && list != "shared_events" {
		return nil, fmt.Errorf("%w: unknown catalog list %q", ErrInvalid, list)
	}
	generic := make(map[string]any, len(fields))
	for k, v := range fields {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var g any
		if err := DecodeJSONUseNumber(b, &g); err != nil {
			return nil, err
		}
		generic[k] = g
	}
	path := entitiesFilePath(archiveDir, visibility, ownerUsername)
	set := func(apply func(m map[string]any)) error {
		_, curRaw, err := readEntitiesFileWithRaw(path)
		if err != nil {
			return err
		}
		arr, _ := curRaw[list].([]any)
		for _, it := range arr {
			if m, ok := it.(map[string]any); ok && m["id"] == id {
				apply(m)
				out, err := MarshalCanonical(curRaw)
				if err != nil {
					return err
				}
				return WriteFileAtomic(path, out, 0o644)
			}
		}
		return fmt.Errorf("%w: %s %s", ErrNotFound, list, id)
	}
	old := map[string]any{}
	had := map[string]bool{}
	if err := set(func(m map[string]any) {
		for k, v := range generic {
			old[k], had[k] = m[k]
			m[k] = v
		}
	}); err != nil {
		return nil, err
	}
	return func() error {
		return set(func(m map[string]any) {
			for k := range generic {
				if had[k] {
					m[k] = old[k]
				} else {
					delete(m, k)
				}
			}
		})
	}, nil
}
