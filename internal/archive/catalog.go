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
	if err := DecodeJSONUseNumber(raw, &m); err != nil {
		return fmt.Errorf("parse archive.json: %w", err)
	}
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
	out, err := MarshalCanonical(m)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
}

func readEntitiesFile(path string) (EntitiesFile, error) {
	empty := EntitiesFile{
		Entities:     []EntityManifest{},
		EntityLinks:  []EntityLinkManifest{},
		SameAs:       []EntitySameAsPair{},
		SharedEvents: []SharedEventManifest{},
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	if err := DecodeJSONUseNumber(raw, &empty); err != nil {
		return empty, err
	}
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
	return empty, nil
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
	ef, err := readEntitiesFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if ent.Extensions == nil {
		ent.Extensions = map[string]any{}
	}
	if ent.Links == nil {
		ent.Links = []RecordLink{}
	}
	ef.Entities = append(ef.Entities, ent)
	out, err := MarshalCanonical(ef)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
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
	ef, err := readEntitiesFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	ef.EntityLinks = append(ef.EntityLinks, el)
	out, err := MarshalCanonical(ef)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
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
	ef, err := readEntitiesFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if ev.Links == nil {
		ev.Links = []RecordLink{}
	}
	ef.SharedEvents = append(ef.SharedEvents, ev)
	out, err := MarshalCanonical(ef)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out, 0o644)
}

// PromoteEntityOnDisk moves entityID from private/<owner>/entities.json into
// <archiveDir>/entities.json, rewriting private/<owner>/entities.json even when
// empty (Must-Fix #7) and preserving all unrelated records and links.
func PromoteEntityOnDisk(locker *EntryLocker, archiveDir, ownerUsername, entityID string) error {
	if locker != nil {
		defer locker.LockArchive(archiveDir)()
	}
	privPath := entitiesFilePath(archiveDir, "private", ownerUsername)
	archPath := entitiesFilePath(archiveDir, "archive", "")

	privEF, err := readEntitiesFile(privPath)
	if err != nil {
		return err
	}
	archEF, err := readEntitiesFile(archPath)
	if err != nil {
		return err
	}

	var promoted *EntityManifest
	keptEnts := make([]EntityManifest, 0, len(privEF.Entities))
	privSet := map[string]bool{}
	for _, ent := range privEF.Entities {
		if ent.ID == entityID {
			copyEnt := ent
			copyEnt.Visibility = "archive"
			promoted = &copyEnt
		} else {
			keptEnts = append(keptEnts, ent)
			privSet[ent.ID] = true
		}
	}
	if promoted == nil {
		return fmt.Errorf("%w: private entity %s", ErrNotFound, entityID)
	}
	privEF.Entities = keptEnts

	// Move any links whose endpoints are now both archive-wide into archEF.
	keptLinks := make([]EntityLinkManifest, 0, len(privEF.EntityLinks))
	for _, el := range privEF.EntityLinks {
		if !privSet[el.FromEntityID] && !privSet[el.ToEntityID] {
			archEF.EntityLinks = append(archEF.EntityLinks, el)
		} else {
			keptLinks = append(keptLinks, el)
		}
	}
	privEF.EntityLinks = keptLinks
	archEF.Entities = append(archEF.Entities, *promoted)

	archRaw, err := MarshalCanonical(archEF)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(archPath, archRaw, 0o644); err != nil {
		return err
	}
	// Always rewrite private entities.json even if empty so reindex never sees duplicates.
	privRaw, err := MarshalCanonical(privEF)
	if err != nil {
		return err
	}
	return WriteFileAtomic(privPath, privRaw, 0o644)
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

	privEF, err := readEntitiesFile(privPath)
	if err != nil {
		return err
	}
	archEF, err := readEntitiesFile(archPath)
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

	archRaw, err := MarshalCanonical(archEF)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(archPath, archRaw, 0o644); err != nil {
		return err
	}
	privRaw, err := MarshalCanonical(privEF)
	if err != nil {
		return err
	}
	return WriteFileAtomic(privPath, privRaw, 0o644)
}
