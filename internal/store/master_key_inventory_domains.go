package store

// CiphertextTargetDomain translates storage identifiers into stable business domains.
func CiphertextTargetDomain(name string) (id, label string) {
	if spec, ok := encryptedRotationTables[name]; ok && spec.domainID != "" {
		return spec.domainID, spec.domainLabel
	}
	return "credential_storage", "凭据存储"
}
