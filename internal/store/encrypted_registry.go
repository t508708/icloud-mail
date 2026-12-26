package store

import (
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"strings"
)

// Registry metadata is shared by rotation, startup validation and inventory.
type encryptedRowField struct {
	expression  string
	destination func(*EncryptedRotationRow) any
}

var (
	rotationCipher         = encryptedRowField{"{cipher}", func(r *EncryptedRotationRow) any { return &r.Ciphertext }}
	rotationAccount        = encryptedRowField{"r.account_id", func(r *EncryptedRotationRow) any { return &r.AccountID }}
	rotationAccountPK      = encryptedRowField{"r.id", func(r *EncryptedRotationRow) any { return &r.AccountID }}
	rotationLogin          = encryptedRowField{accountLoginSQLExpr, func(r *EncryptedRotationRow) any { return &r.LoginID }}
	rotationGeneration     = encryptedRowField{"r.generation_no", func(r *EncryptedRotationRow) any { return &r.Generation }}
	rotationStatus         = encryptedRowField{"r.status", func(r *EncryptedRotationRow) any { return &r.Status }}
	rotationKey            = encryptedRowField{"r.key_id", func(r *EncryptedRotationRow) any { return &r.KeyID }}
	rotationFrameworkLogin = encryptedRowField{"r.apple_id", func(r *EncryptedRotationRow) any { return &r.LoginSnapshot }}
	rotationLoginSnapshot  = encryptedRowField{"r.login_id_snapshot", func(r *EncryptedRotationRow) any { return &r.LoginSnapshot }}
	rotationDSIDSnapshot   = encryptedRowField{"r.dsid_snapshot", func(r *EncryptedRotationRow) any { return &r.DSIDSnapshot }}
	rotationOrganizer      = encryptedRowField{"r.organizer_account_id", func(r *EncryptedRotationRow) any { return &r.OrganizerAccountID }}
	rotationTargetAccount  = encryptedRowField{"r.target_account_id", func(r *EncryptedRotationRow) any { return &r.TargetAccountID }}
	rotationOwner          = encryptedRowField{"r.owner_admin_id", func(r *EncryptedRotationRow) any { return &r.OwnerAdminID }}
	rotationEmailHash      = encryptedRowField{"r.target_email_hash", func(r *EncryptedRotationRow) any { return &r.TargetEmailHash }}
)

type rotationTargetSpec struct {
	target             string
	table              string
	pkColumn           string
	pkIsInt            bool
	cipherColumn       string
	modernVersion      string
	legacyVersion      string
	joinsAccount       bool
	rowFields          []encryptedRowField
	casFields          []encryptedRowField
	startupKind        string
	startupID          string
	startupIdentity    string
	legacyColumn       string
	startupSelect      string
	startupFrom        string
	startupWherePrefix string
	startupOrder       string
	domainID           string
	domainLabel        string
	rewrap             func(*secure.Cipher, EncryptedRotationRow, bool) (string, error)
}

var encryptedTableRegistry = []rotationTargetSpec{
	{
		target: "apple_native_devices", table: "apple_native_devices",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "device_ciphertext",
		modernVersion: "an2", legacyVersion: "an1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin},
		legacyColumn:  "ciphertext",
		startupSelect: "d.account_id, COALESCE(a.email, ''), COALESCE(a.apple_login_id, ''), d.{cipher}", startupFrom: " d LEFT JOIN accounts a ON a.id = d.account_id", startupWherePrefix: "d.", startupOrder: " ORDER BY d.account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			value, readErr := cipher.DecryptNativeDevice(row.AccountID, row.Ciphertext, row.LoginID)
			return rewrapCiphertextValue(active, value, readErr, func(value domain.NativeDeviceSecrets) (string, error) {
				return cipher.EncryptNativeDevice(row.AccountID, value, row.LoginID)
			})
		},
		domainID: "native_device_auth", domainLabel: "原生设备认证凭据",
	},
	{
		target: "apple_native_sessions", table: "apple_native_sessions",
		casFields: []encryptedRowField{rotationAccount, rotationCipher, rotationStatus},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "ans2", legacyVersion: "ans1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin, rotationStatus},
		legacyColumn:  "ciphertext",
		startupSelect: "ns.account_id, COALESCE(a.email, ''), COALESCE(a.apple_login_id, ''), ns.{cipher}", startupFrom: " ns LEFT JOIN accounts a ON a.id = ns.account_id", startupWherePrefix: "ns.", startupOrder: " ORDER BY ns.account_id",
		rewrap:   rewrapNativeSession,
		domainID: "native_account_session", domainLabel: "原生主号会话",
	},
	{
		target: "apple_aps_devices", table: "apple_aps_devices",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "encrypted_payload",
		modernVersion: "aap2", legacyVersion: "aap1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin},
		legacyColumn:  "ciphertext",
		startupSelect: "account_id, {cipher}", startupFrom: "", startupWherePrefix: "", startupOrder: " ORDER BY account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 {
				return "", ErrKeyRotationInput
			}
			value, readErr := cipher.DecryptAppleAPS(row.AccountID, row.Ciphertext)
			return rewrapCiphertextValue(active, value, readErr, func(value secure.AppleAPSSecrets) (string, error) {
				return cipher.EncryptAppleAPS(row.AccountID, value)
			})
		},
		domainID: "push_device_auth", domainLabel: "推送设备认证凭据",
	},
	{
		target: "apple_store_sessions", table: "apple_store_sessions",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "encrypted_payload",
		modernVersion: "ast2", legacyVersion: "ast1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin},
		legacyColumn:  "ciphertext",
		startupSelect: "st.account_id, COALESCE(a.email, ''), COALESCE(a.apple_login_id, ''), st.{cipher}", startupFrom: " st LEFT JOIN accounts a ON a.id = st.account_id", startupWherePrefix: "st.", startupOrder: " ORDER BY st.account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			value, readErr := cipher.DecryptAppleStoreSession(row.AccountID, row.Ciphertext, row.LoginID)
			return rewrapCiphertextValue(active, value, readErr, func(value domain.AppleStoreSecrets) (string, error) {
				return cipher.EncryptAppleStoreSession(row.AccountID, value, row.LoginID)
			})
		},
		domainID: "store_account_session", domainLabel: "商店账号会话",
	},
	{
		target: "device_generations", table: "device_generations",
		casFields: []encryptedRowField{rotationAccount, rotationCipher, rotationGeneration, rotationKey},
		pkColumn:  "id", pkIsInt: false, cipherColumn: "encrypted_bundle",
		modernVersion: "dg2", legacyVersion: "dg1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin, rotationGeneration, rotationKey},
		legacyColumn:  "profile_ciphertext",
		startupSelect: "g.account_id, g.{generation}, COALESCE(a.email, ''), COALESCE(a.apple_login_id, ''), g.{cipher}", startupFrom: " g LEFT JOIN accounts a ON a.id = g.account_id", startupWherePrefix: "g.", startupOrder: " ORDER BY g.account_id, g.{generation}",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.Generation < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			value, readErr := cipher.DecryptDeviceGeneration(row.AccountID, row.Generation, row.Ciphertext, row.LoginID)
			return rewrapCiphertextValue(active, value, readErr, func(value []byte) (string, error) {
				return cipher.EncryptDeviceGeneration(row.AccountID, row.Generation, value, row.LoginID)
			})
		},
		domainID: "device_identity", domainLabel: "设备身份资料",
	},
	{
		target: "accounts", table: "accounts",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "ap2", legacyVersion: "v1", joinsAccount: false,
		rowFields:   []encryptedRowField{rotationAccountPK},
		startupKind: "imap", startupID: "id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			accountID, idErr := resolvePositiveRowIntID(row.AccountID, row.EntityID, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			plain, readErr := cipher.DecryptAccountPassword(accountID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptAccountPassword(accountID, plain)
			})
		},
		domainID: "account_access", domainLabel: "主号访问凭据",
	},
	{
		target: "mail_receivers", table: "mail_receivers",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "mrp2", legacyVersion: "v1", joinsAccount: false,
		startupSelect: "id, {cipher}", startupFrom: "", startupWherePrefix: "", startupOrder: " ORDER BY id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			receiverID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			plain, readErr := cipher.DecryptReceiverPassword(receiverID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptReceiverPassword(receiverID, plain)
			})
		},
		domainID: "mail_receiver_access", domainLabel: "收件服务访问凭据",
	},
	{
		target: "account_proxy_configs:endpoint", table: "account_proxy_configs",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "endpoint_ciphertext",
		modernVersion: "apc2", legacyVersion: "v1", joinsAccount: false,
		rowFields:   []encryptedRowField{rotationAccount},
		startupKind: "proxy_endpoint", startupID: "account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			accountID, idErr := resolvePositiveRowIntID(row.AccountID, row.EntityID, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			field := "endpoint"
			if row.Table == "account_proxy_configs:upstream" {
				field = "upstream"
			}
			plain, readErr := cipher.DecryptAccountProxyValue(accountID, field, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptAccountProxyValue(accountID, field, plain)
			})
		},
		domainID: "proxy_endpoint_access", domainLabel: "代理连接凭据",
	},
	{
		target: "account_proxy_configs:upstream", table: "account_proxy_configs",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "upstream_ciphertext",
		modernVersion: "apc2", legacyVersion: "v1", joinsAccount: false,
		rowFields:   []encryptedRowField{rotationAccount},
		startupKind: "proxy_upstream", startupID: "account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			accountID, idErr := resolvePositiveRowIntID(row.AccountID, row.EntityID, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			field := "endpoint"
			if row.Table == "account_proxy_configs:upstream" {
				field = "upstream"
			}
			plain, readErr := cipher.DecryptAccountProxyValue(accountID, field, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptAccountProxyValue(accountID, field, plain)
			})
		},
		domainID: "proxy_upstream_access", domainLabel: "上游代理凭据",
	},
	{
		target: "system_default_proxy_config:endpoint", table: "system_default_proxy_config",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "endpoint_ciphertext",
		modernVersion: "spc2", legacyVersion: "v1", joinsAccount: false,
		startupSelect: "endpoint_ciphertext, upstream_ciphertext", startupFrom: "", startupWherePrefix: "", startupOrder: "",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			id, idErr := resolvePositiveRowIntID(0, row.EntityID, row.RowID)
			if idErr != nil || id != 1 {
				return "", ErrKeyRotationInput
			}
			field := "endpoint"
			if row.Table == "system_default_proxy_config:upstream" {
				field = "upstream"
			}
			plain, readErr := cipher.DecryptSystemProxyValue(field, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptSystemProxyValue(field, plain)
			})
		},
		domainID: "system_default_proxy_endpoint", domainLabel: "全局默认落地代理凭据",
	},
	{
		target: "system_default_proxy_config:upstream", table: "system_default_proxy_config",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "upstream_ciphertext",
		modernVersion: "spc2", legacyVersion: "v1", joinsAccount: false,
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			id, idErr := resolvePositiveRowIntID(0, row.EntityID, row.RowID)
			if idErr != nil || id != 1 {
				return "", ErrKeyRotationInput
			}
			field := "endpoint"
			if row.Table == "system_default_proxy_config:upstream" {
				field = "upstream"
			}
			plain, readErr := cipher.DecryptSystemProxyValue(field, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptSystemProxyValue(field, plain)
			})
		},
		domainID: "system_default_proxy_upstream", domainLabel: "全局默认前置代理凭据",
	},
	{
		target: "pool_clients", table: "pool_clients",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: false, cipherColumn: "webhook_secret_ciphertext",
		modernVersion: "whs2", legacyVersion: "v1", joinsAccount: false,
		startupSelect: "id, {cipher}", startupFrom: "", startupWherePrefix: "", startupOrder: " ORDER BY id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			plain, readErr := cipher.DecryptWebhookSecret(row.RowID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptWebhookSecret(row.RowID, plain)
			})
		},
		domainID: "pool_webhook_auth", domainLabel: "邮箱池回调凭据",
	},
	{
		target: "pending_alias_api_keys", table: "pending_alias_api_keys",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "alias_id", pkIsInt: true, cipherColumn: "api_key_ciphertext",
		modernVersion: "ak2", legacyVersion: "ak1", joinsAccount: false,
		startupKind: "pending_alias_api_key", startupID: "alias_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			aliasID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			plain, readErr := cipher.DecryptPendingAliasAPIKeyV2(aliasID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptPendingAliasAPIKeyV2(aliasID, plain)
			})
		},
		domainID: "pending_alias_access", domainLabel: "待发布隐私邮箱凭据",
	},
	{
		target: "hme_creation_intents", table: "hme_creation_intents",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "id", pkIsInt: false, cipherColumn: "api_key_ciphertext",
		modernVersion: "ak2i", legacyVersion: "ak1", joinsAccount: false,
		rowFields:     []encryptedRowField{rotationAccount},
		startupSelect: "account_id, {cipher}", startupFrom: "", startupWherePrefix: "", startupOrder: " ORDER BY id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 {
				return "", ErrKeyRotationInput
			}
			plain, readErr := cipher.DecryptHMEIntentAPIKey(row.AccountID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptHMEIntentAPIKey(row.AccountID, plain)
			})
		},
		domainID: "alias_creation_access", domainLabel: "隐私邮箱创建凭据",
	},
	{
		target: "aliases", table: "aliases",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "credential_ciphertext",
		modernVersion: "mc2", legacyVersion: "mc1", joinsAccount: false,
		startupKind: "alias_credentials", startupID: "id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			aliasID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
			if idErr != nil {
				return "", idErr
			}
			creds, readErr := cipher.DecryptAliasCredentials(aliasID, row.Ciphertext)
			return rewrapCiphertextValue(active, creds, readErr, func(creds domain.AliasCredentials) (string, error) {
				return cipher.EncryptAliasCredentials(aliasID, creds)
			})
		},
		domainID: "alias_route_access", domainLabel: "隐私邮箱路由密钥",
	},
	{
		target: "apple_web_sessions", table: "apple_web_sessions",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
		rowFields:   []encryptedRowField{rotationAccount, rotationLogin},
		startupKind: "apple", startupID: "account_id",
		startupIdentity: "a.email, a.apple_login_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			channel := "icloud_web"
			if row.Table == "apple_account_sessions" {
				channel = "account_web"
			}
			plain, readErr := cipher.DecryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, plain)
			})
		},
		domainID: "icloud_web_session", domainLabel: "云端网页会话",
	},
	{
		target: "apple_account_sessions", table: "apple_account_sessions",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
		rowFields:   []encryptedRowField{rotationAccount, rotationLogin},
		startupKind: "apple_account", startupID: "account_id",
		startupIdentity: "a.email, a.apple_login_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			channel := "icloud_web"
			if row.Table == "apple_account_sessions" {
				channel = "account_web"
			}
			plain, readErr := cipher.DecryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, plain)
			})
		},
		domainID: "account_web_session", domainLabel: "主号网页会话",
	},
	{
		target: "account_auto_login_configs", table: "account_auto_login_configs",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "credentials_ciphertext",
		modernVersion: "al2", legacyVersion: "al1", joinsAccount: true,
		rowFields:     []encryptedRowField{rotationAccount, rotationLogin},
		startupSelect: "c.account_id, a.email, a.apple_login_id, c.{cipher}", startupFrom: " c JOIN accounts a ON a.id = c.account_id", startupWherePrefix: "c.", startupOrder: " ORDER BY c.account_id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" {
				return "", ErrKeyRotationInput
			}
			payload, readErr := cipher.DecryptAutoLoginCredentialsV2(row.AccountID, row.LoginID, row.Ciphertext)
			return rewrapCiphertextValue(active, payload, readErr, func(payload []byte) (string, error) {
				return cipher.EncryptAutoLoginCredentialsV2(row.AccountID, row.LoginID, payload)
			})
		},
		domainID: "account_login_access", domainLabel: "主号登录凭据",
	},
	{
		target: "apple_family_invitations", table: "apple_family_invitations",
		casFields: []encryptedRowField{rotationOrganizer, rotationTargetAccount, rotationOwner, rotationEmailHash, rotationCipher},
		pkColumn:  "id", pkIsInt: false, cipherColumn: "encrypted_invite_code",
		modernVersion: "afi2", legacyVersion: "afi1", joinsAccount: false,
		rowFields:     []encryptedRowField{rotationOrganizer, rotationTargetAccount, rotationOwner, rotationEmailHash},
		startupSelect: "id, organizer_account_id, target_account_id, owner_admin_id, target_email_hash, {cipher}", startupFrom: "", startupWherePrefix: "", startupOrder: " ORDER BY id",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.OrganizerAccountID < 1 || row.TargetAccountID < 1 || row.OwnerAdminID < 0 || strings.TrimSpace(row.TargetEmailHash) == "" {
				return "", ErrKeyRotationInput
			}
			code, readErr := cipher.DecryptFamilyInviteCodeV2(
				row.RowID, row.OrganizerAccountID, row.TargetAccountID, row.OwnerAdminID, row.TargetEmailHash, row.Ciphertext,
			)
			return rewrapCiphertextValue(active, code, readErr, func(code string) (string, error) {
				return cipher.EncryptFamilyInviteCodeV2(
					row.RowID, row.OrganizerAccountID, row.TargetAccountID, row.OwnerAdminID, row.TargetEmailHash, code,
				)
			})
		},
		domainID: "family_invitation_access", domainLabel: "家庭邀请凭据",
	},
	{
		target: "device_app_passwords", table: "device_app_passwords",
		casFields: []encryptedRowField{rotationAccount, rotationCipher},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "app2", legacyVersion: "", joinsAccount: false,
		rowFields:   []encryptedRowField{rotationAccount},
		startupKind: "device_app_password", startupID: "account_id",
		rewrap:   rewrapAppPassword,
		domainID: "device_app_access", domainLabel: "设备应用专用凭据",
	},
	{
		target: "apple_store_sessions:framework", table: "apple_store_sessions",
		casFields: []encryptedRowField{rotationAccount, rotationCipher, rotationFrameworkLogin},
		pkColumn:  "account_id", pkIsInt: true, cipherColumn: "store_framework_state_enc",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
		rowFields:   []encryptedRowField{rotationAccount, rotationLogin, rotationFrameworkLogin},
		startupKind: "store_framework", startupID: "account_id",
		startupIdentity: "r.apple_id, ''",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			if row.AccountID < 1 || row.LoginID == "" || strings.ToLower(strings.TrimSpace(row.LoginSnapshot)) != row.LoginID {
				return "", ErrKeyRotationInput
			}
			// Framework state has its own channel and may use the old auto-login fallback.
			codec := Store{rowCipher: cipher}
			plain, readErr := codec.decryptStoreFrameworkState(row.AccountID, row.LoginSnapshot, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return codec.encryptStoreFrameworkState(row.AccountID, row.LoginSnapshot, plain)
			})
		},
		domainID: "store_framework_state", domainLabel: "商店会话框架状态",
	},
	{
		target: "apple_app_passwords", table: "apple_app_passwords",
		casFields: []encryptedRowField{rotationAccount, rotationCipher, rotationStatus, rotationLoginSnapshot, rotationDSIDSnapshot},
		pkColumn:  "id", pkIsInt: true, cipherColumn: "password_enc",
		modernVersion: "as2", legacyVersion: "app2",
		rowFields:   []encryptedRowField{rotationAccount, rotationStatus, rotationLoginSnapshot, rotationDSIDSnapshot, rotationLogin},
		startupKind: "apple_app_password", startupID: "account_id",
		startupIdentity: "r.login_id_snapshot, r.dsid_snapshot",
		rewrap:          rewrapAppPassword,
		domainID:        "apple_app_password_vault", domainLabel: "托管应用专用密码",
	},
	{
		target: "pool_clients:token", table: "pool_clients",
		casFields: []encryptedRowField{rotationCipher},
		pkColumn:  "id", pkIsInt: false, cipherColumn: "token_ciphertext",
		modernVersion: "pck2",
		startupSelect: "id, {cipher}, token_hash", startupFrom: "", startupWherePrefix: "", startupOrder: "",
		rewrap: func(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
			plain, readErr := cipher.DecryptPoolClientToken(row.RowID, row.Ciphertext)
			return rewrapCiphertextValue(active, plain, readErr, func(plain string) (string, error) {
				return cipher.EncryptPoolClientToken(row.RowID, plain)
			})
		},
	},
}

var encryptedRotationTables = func() map[string]rotationTargetSpec {
	specs := make(map[string]rotationTargetSpec, len(encryptedTableRegistry))
	for _, spec := range encryptedTableRegistry {
		specs[spec.target] = spec
	}
	return specs
}()

// EncryptedRotationTargets preserves the legacy native/device prefix order.
var EncryptedRotationTargets = func() []string {
	targets := make([]string, 0, len(encryptedTableRegistry))
	for _, spec := range encryptedTableRegistry {
		targets = append(targets, spec.target)
	}
	return targets
}()

type ciphertextInventoryTarget struct {
	name, table, column, versionHint string
}

var ciphertextInventoryTargets = func() []ciphertextInventoryTarget {
	targets := make([]ciphertextInventoryTarget, 0, len(EncryptedRotationTargets))
	for _, name := range EncryptedRotationTargets {
		spec := encryptedRotationTables[name]
		targets = append(targets, ciphertextInventoryTarget{name, spec.table, spec.cipherColumn, spec.modernVersion})
	}
	return targets
}()

var extendedCiphertextStartupOrder = []string{
	"mail_receivers",
	"pool_clients:token",
	"pool_clients",
	"hme_creation_intents",
	"account_auto_login_configs",
	"apple_family_invitations",
	"apple_native_devices",
	"apple_native_sessions",
	"apple_aps_devices",
	"apple_store_sessions",
	"device_generations",
	"system_default_proxy_config:endpoint",
}

func rewrapCiphertextValue[T any](active bool, value T, readErr error, encrypt func(T) (string, error)) (string, error) {
	if payload, ok := any(value).([]byte); ok {
		defer clear(payload)
	}
	if readErr != nil {
		return "", readErr
	}
	if active {
		return "", nil
	}
	return encrypt(value)
}

func rewrapNativeSession(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
	if row.AccountID < 1 || row.LoginID == "" {
		return "", ErrKeyRotationInput
	}
	if row.Status != "delegate_failed" {
		value, err := cipher.DecryptNativeSession(row.AccountID, row.Ciphertext, row.LoginID)
		if err == nil {
			return rewrapCiphertextValue(active, value, nil, func(value domain.NativeSessionSecrets) (string, error) {
				return cipher.EncryptNativeSession(row.AccountID, value, row.LoginID)
			})
		}
		if row.Status != "expired" {
			return "", err
		}
	}
	// An expired row may still contain a checkpoint envelope.
	value, err := cipher.DecryptNativeCheckpoint(row.AccountID, row.Ciphertext, row.LoginID)
	return rewrapCiphertextValue(active, value, err, func(value domain.NativeSessionSecrets) (string, error) {
		return cipher.EncryptNativeRootCheckpoint(row.AccountID, value, row.LoginID)
	})
}

func rewrapAppPassword(cipher *secure.Cipher, row EncryptedRotationRow, active bool) (string, error) {
	if row.AccountID < 1 {
		return "", ErrKeyRotationInput
	}
	if _, err := resolvePositiveRowIntID(row.EntityID, 0, row.RowID); err != nil {
		return "", err
	}
	if row.Table == "apple_app_passwords" && row.LoginSnapshot != "" {
		plain, err := decryptAppleAppPasswordSnapshot(cipher, row.AccountID, row.LoginSnapshot, row.DSIDSnapshot, row.Ciphertext)
		return rewrapCiphertextValue(active, plain, err, func(plain string) (string, error) {
			return cipher.EncryptAppleSessionForAccount(row.AccountID, row.LoginSnapshot, appleAppPasswordChannel(row.DSIDSnapshot), plain)
		})
	}
	if row.Table == "apple_app_passwords" && row.DSIDSnapshot != "" {
		return "", ErrKeyRotationInput
	}
	plain, err := cipher.DecryptAppPassword(row.AccountID, row.Ciphertext)
	return rewrapCiphertextValue(active, plain, err, func(plain string) (string, error) {
		return cipher.EncryptAppPassword(row.AccountID, plain)
	})
}
