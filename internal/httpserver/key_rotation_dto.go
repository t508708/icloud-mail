package httpserver

import (
	"regexp"
	"strconv"
	"strings"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/store"

	"github.com/gin-gonic/gin"
)

var diagnosticKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
var diagnosticQuarterKeyIDPattern = regexp.MustCompile(`(?i)^k\d{4}q[1-4]$`)

func diagnosticKeyID(id string) string {
	lower := strings.ToLower(id)
	if id == "" {
		return ""
	}
	if !diagnosticKeyIDPattern.MatchString(id) || strings.Contains(lower, "env_") || strings.Contains(lower, "icloud_") || strings.Contains(lower, "secret") || strings.Contains(lower, "cipher") || strings.Contains(lower, "password") || strings.Contains(lower, "token") || len(id) >= 32 {
		return "configured_key"
	}
	// Quarter-style identifiers are an internal key-ring implementation detail,
	// unlike the short compatibility labels used in existing diagnostics.
	if diagnosticQuarterKeyIDPattern.MatchString(id) {
		return "主轮换密钥（当前在用）"
	}
	return id
}

func diagnosticKeyCounts(counts map[string]int64) map[string]int64 {
	clean := make(map[string]int64, len(counts))
	for id, count := range counts {
		clean[diagnosticKeyID(id)] += count
	}
	return clean
}

func keyRotationJobDTO(job *applefamily.KeyRotationJobStatus) *applefamily.KeyRotationJobStatus {
	if job == nil {
		return nil
	}
	clean := *job
	clean.TargetKeyID = diagnosticKeyID(job.TargetKeyID)
	if clean.CursorTable != "" {
		clean.CursorTable, _ = store.CiphertextTargetDomain(clean.CursorTable)
	}
	// Some targets use caller-selected string IDs as their durable cursor.
	if clean.CursorID != "" {
		if _, err := strconv.ParseUint(clean.CursorID, 10, 64); err != nil {
			clean.CursorID = ""
		}
	}
	// Durable failures may contain driver diagnostics or encrypted input fragments.
	if clean.LastErrorMessage != "" {
		clean.LastErrorMessage = "轮换处理未完成，请查看服务端诊断记录"
	}
	return &clean
}

func keyRotationStatusDTO(status applefamily.KeyRotationStatus) gin.H {
	ids := make([]string, 0, len(status.LoadedKeyIDs))
	for _, id := range status.LoadedKeyIDs {
		ids = append(ids, diagnosticKeyID(id))
	}
	return gin.H{
		"source": "keyring_configured", "key_source": "keyring_configured",
		"active_key_id": diagnosticKeyID(status.ActiveKeyID), "loaded_key_ids": ids,
		"v2_write_enabled": status.V2WriteEnabled, "reject_unkeyed_tokens": status.RejectUnkeyedTokens,
		"job": keyRotationJobDTO(status.Job),
	}
}

func keyInventoryDTO(inv store.CiphertextKeyInventory) store.CiphertextKeyInventory {
	clean := inv
	clean.BoundKeyID = diagnosticKeyID(inv.BoundKeyID)
	clean.ByKeyID, clean.V2ByKeyID = diagnosticKeyCounts(inv.ByKeyID), diagnosticKeyCounts(inv.V2ByKeyID)
	clean.ByTarget = make(map[string]map[string]int64, len(inv.ByTarget))
	for name, counts := range inv.ByTarget {
		id, _ := store.CiphertextTargetDomain(name)
		clean.ByTarget[id] = diagnosticKeyCounts(counts)
	}
	clean.Targets = make([]store.CiphertextTargetSummary, 0, len(inv.Targets))
	for _, target := range inv.Targets {
		target.Name, target.DomainLabel = store.CiphertextTargetDomain(target.Name)
		target.HasRecords = target.NonEmptyRows > 0
		target.Table, target.Column, target.V2EnvelopePrefix = "", "", ""
		target.ByKeyID, target.V2ByKeyID = diagnosticKeyCounts(target.ByKeyID), diagnosticKeyCounts(target.V2ByKeyID)
		clean.Targets = append(clean.Targets, target)
	}
	return clean
}
