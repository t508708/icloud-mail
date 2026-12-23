package domain

import (
	"net/mail"
	"regexp"
	"strings"
)

var hmeRouteTag = regexp.MustCompile(`^[a-z0-9]+$`)

// NormalizeAppleHMESender restores presentation text only. Neither the encoded
// From address nor the HME sender parameter authenticates the original sender.
func NormalizeAppleHMESender(addr, hmeSender string) string {
	original := NormalizeEmail(addr)
	local, host, ok := strings.Cut(original, "@")
	if !ok || host != "icloud.com" && host != "me.com" && host != "icloud.com.cn" {
		return original
	}
	if sender := NormalizeEmail(hmeSender); validHMESenderAddress(sender) {
		return sender
	}
	at := strings.LastIndex(local, "_at_")
	if at < 1 {
		return original
	}
	user, encoded := local[:at], local[at+4:]
	end := strings.LastIndexByte(encoded, '_')
	if end < 1 || end == len(encoded)-1 {
		return original
	}
	if !hmeRouteTag.MatchString(encoded[end+1:]) {
		return original
	}
	labels := strings.Split(encoded[:end], "_")
	for extra := 0; extra < 2 && len(labels) > 2; extra++ {
		tag := labels[len(labels)-1]
		if !strings.ContainsAny(tag, "0123456789") || !hmeRouteTag.MatchString(tag) {
			break
		}
		labels = labels[:len(labels)-1]
	}
	restored := user + "@" + strings.Join(labels, ".")
	if !validHMESenderAddress(restored) {
		return original
	}
	tld := restored[strings.LastIndexByte(restored, '.')+1:]
	if len(tld) < 2 || len(tld) > 24 {
		return original
	}
	for _, ch := range tld {
		if ch < 'a' || ch > 'z' {
			return original
		}
	}
	return restored
}

func validHMESenderAddress(value string) bool {
	if len(value) > 320 || strings.ContainsAny(value, " \t\r\n<>\";,()") {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Name != "" || parsed.Address != value {
		return false
	}
	_, host, _ := strings.Cut(value, "@")
	local, _, _ := strings.Cut(value, "@")
	for _, ch := range local {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.ContainsRune(".!#$%&'*+/=?^_`{|}~-", ch)) {
			return false
		}
	}
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

// SenderDisplayEmail leaves the stored sender identity available in Email.
func (a MailAddress) SenderDisplayEmail() string {
	return NormalizeAppleHMESender(a.Email, a.DisplayEmail)
}

// PopulateHMESenderDisplay also restores rows archived before display metadata.
func PopulateHMESenderDisplay(addresses []MailAddress, hmeSender string) {
	for i := range addresses {
		sender := hmeSender
		if sender == "" {
			sender = addresses[i].DisplayEmail
		}
		shown := NormalizeAppleHMESender(addresses[i].Email, sender)
		if shown != NormalizeEmail(addresses[i].Email) {
			addresses[i].DisplayEmail = shown
		} else {
			addresses[i].DisplayEmail = ""
		}
	}
}
