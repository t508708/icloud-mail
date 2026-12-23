package apple

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

func (c *Client) ReactivateAlias(ctx context.Context, session Session, anonymousID string) (Session, error) {
	return c.mutateAlias(ctx, session, anonymousID, "/v1/hme/reactivate", "reactivate Hide My Email alias")
}

func (c *Client) UpdateMetadata(ctx context.Context, session Session, anonymousID, label, note string) (result Session, err error) {
	const operation = "update Hide My Email metadata"
	result = session
	if !validHMEAnonymousID(anonymousID) {
		return result, operationError(operation, ErrInvalidConfig, 0, errors.New("invalid Hide My Email anonymous ID"))
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	if result.PremiumMailSettingsURL == "" || result.DSID == "" {
		return result, operationError(operation, ErrInvalidSession, 0, nil)
	}
	requestURL, err := c.premiumMailSettingsRequestURL(result, "/v1/hme/updateMetaData")
	if err != nil {
		return result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	response, err := op.request(ctx, operation, http.MethodPost, requestURL,
		map[string]string{"anonymousId": anonymousID, "label": label, "note": note}, op.serviceHeadersForURL(requestURL))
	if err != nil {
		return result, nonRetryableAppleError(err)
	}
	if err := decodeHMEMutation(operation, response); err != nil {
		return result, nonRetryableAppleError(err)
	}
	return result, nil
}
