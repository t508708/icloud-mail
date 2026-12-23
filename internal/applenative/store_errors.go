package applenative

import (
	"net/http"
	"regexp"
	"strings"
)

var (
	termsIDPattern      = regexp.MustCompile(`^[0-9]{1,16}$`)
	safeStoreCodeRe     = regexp.MustCompile(`^-?[A-Za-z0-9_.-]{1,32}$`)
)

type PurchaseTermsError struct{ Version string }

func (e *PurchaseTermsError) Error() string { return ErrPurchaseTerms.Error() }
func (e *PurchaseTermsError) Unwrap() error { return ErrPurchaseTerms }

func safeStoreFailureType(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || !safeStoreCodeRe.MatchString(clean) {
		return ""
	}
	return clean
}

func containsAnySubstring(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func storePurchaseRejection(doc map[string]any) error {
	// Only classify known phrases and bounded failure codes; never return Apple's arbitrary response text.
	failureType := safeStoreFailureType(storeValue(doc["failureType"]))
	text := strings.ToLower(storeValue(subscriptionField(doc, "customerMessage")) + " " + storeValue(subscriptionField(doc, "message")))
	var (
		kind        = ErrPurchaseRejected
		messageKind = "purchase_rejected"
	)
	switch {
	case (strings.Contains(text, "insufficient") && containsAnySubstring(text, "balance", "credit", "funds")) ||
		containsAnySubstring(text,
			"余额不足", "餘額不足",
			"saldo insuficiente", "crédito insuficiente",
			"solde insuffisant",
			"nicht genügend guthaben", "guthaben reicht nicht",
			"残高が不足", "残高不足",
			"잔액이 부족", "잔액 부족",
			"yetersiz bakiye",
			"недостаточно средств",
		):
		kind = ErrInsufficientBalance
		messageKind = "insufficient_balance"
	case containsAnySubstring(text,
		"payment method", "billing information", "payment information", "verification required",
		"付款方式", "帳單資訊", "账单信息",
		"forma de pagamento", "método de pagamento", "informações de cobrança",
		"método de pago", "forma de pago", "información de facturación",
		"mode de paiement", "informations de facturation",
		"zahlungsmethode", "abrechnungsdaten",
		"お支払い方法", "請求先情報",
		"지불 방법", "결제 방법", "청구 정보",
		"ödeme yöntemi",
		"способ оплаты",
	):
		kind = ErrPaymentRequired
		messageKind = "payment_required"
	case containsAnySubstring(text,
		"family organizer", "ask to buy",
		"家庭组织者", "家庭組織者",
		"organizador da família", "organizador familiar",
		"organizador de la familia",
		"responsable familial", "organisateur familial",
		"familienorganisator",
		"ファミリー管理者",
		"가족 대표",
		"aile düzenleyicisi",
		"организатор семейного доступа",
	):
		kind = ErrFamilyBillingRestricted
		messageKind = "family_billing_restricted"
	case failureType == "3028" || failureType == "3029" || failureType == "2059":
		kind = ErrPaymentRequired
		messageKind = "payment_required"
	}
	if failureType != "" {
		return &StoreUpstreamError{
			Stage:       "buy_product",
			HTTPStatus:  http.StatusOK,
			FailureType: failureType,
			MessageKind: messageKind,
			Err:         kind,
		}
	}
	return kind
}
