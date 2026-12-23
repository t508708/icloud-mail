# iCloud receiver and browser trust

The original receiver uses `imap.mail.me.com:993` with certificate-verified TLS
1.2 or newer. It never selects a different port automatically. An Apple
`AUTHENTICATIONFAILED` response occurs after the TLS connection succeeds;
check the account-specific App password rather than changing SSL settings.

## Optional Web Mail receiver

Protocol reference:
[iCloud-Privacy-Mail](https://github.com/q1953258942/iCloud-Privacy-Mail),
`internal/app/icloud_client.go`, revision `3a839c7a6fb1a2f33b6cc680f4be63ae224fd165`.
The reference implements real Mail APIs in addition to the separate Hide My
Email address directory. `pyicloud` and the HME-only API are not interchangeable
Mail implementations.

Select `iCloud Web Mail` in the account's receiver controls after authenticating
the iCloud Web connection. This uses the saved encrypted Web session, not the
Apple Account creation session or the IMAP App password. Existing accounts keep
IMAP until the administrator explicitly selects Web Mail. Forwarded/custom
IMAP accounts keep their configured mail source.

Each authenticated retrieval request shares the existing per-alias in-flight
operation and two-second successful-result cache. Each caller can cancel its own
wait without cancelling the shared job, which has its own timeout. Admission is
bounded before starting a job; account serialization, the configured minimum
fetch interval and global concurrency limit still apply. Public inbox access is
authenticated again after retrieval finishes, so a link revoked during the wait
does not return content.

Requests use the account's dynamic `mccgateway` service. Older encrypted sessions
can derive it from the matching Apple `mailws`/`maildomainws` host. The four
read operations are folder query, thread search, thread metadata, and message
text parts. Directory sync still manages addresses and does not trigger these
mail requests.

Limits and semantics:

- Only INBOX is read. Each fetch handles up to 20 threads and 32 messages.
  Pagination expands the supported `maxResults` window from 20 through 40 and
  subsequent doubled sizes up to 1024; it does not send an offset parameter.
  Long threads continue by descending UID using the saved `BeforeUID` position.
  Exhausting the 1024-thread window is recorded, and the next page returns
  `ErrWebMailWindowLimit` to identify incomplete history.
- Full parsed recipient equality is required before downloading text. Before
  publication, the existing trusted HME/delivery-header classifier rechecks the
  target. Display names and substring matches never grant access to another
  alias's content.
- Only text parts are fetched, with at most eight parts and 64 KiB of retained
  body per message, and 512 KiB retained across a fetch. Truncation preserves
  UTF-8 and records `BodyTruncated`. Attachments are not downloaded. The local MIME file
  is a text projection identified by `X-Mail-Archive-Source`; it is not an
  original RFC822 download. Existing complete MIME archives remain intact.
- Existing archive identifiers deduplicate INBOX objects by their UIDVALIDITY
  and UID. Web reads never advance account or alias IMAP cursors.
- One `WebMailCursor` is stored per encrypted Web session. Its scope includes
  DSID, INBOX identifier, recipient and UIDVALIDITY. A different recipient or
  inbox generation resets the position. Fetching returns `HasMore` and
  `NextCursor` internally without moving the saved position. Only successful
  durable archive publication invokes `AfterPublish` to advance it; failed
  publication leaves the position available for a later retry.
- Updated cookies and session data are saved separately with a current-session
  comparison. A replaced login, disabled account, changed identity or changed
  proxy prevents an older retrieval or publication callback from overwriting
  current state. An archive timestamp update alone permits cursor advancement.
- A retained previous forwarding owner is read as one whole INBOX, and archive
  routing distributes messages to the appropriate aliases, avoiding one owner
  read for each alias.
- `dontMarkAsRead` is always true. Legacy consumption remains local in Web Mail
  mode and does not queue an IMAP flag update. Existing queued IMAP work is
  suspended while that account selects Web Mail.
- Web authentication errors stop further mail requests until a newer trusted
  Web login/validation is saved. They retain independently useful creation and
  directory sessions. A successful later mail publication clears mail errors.

## Trust retention

Both login protocols already send `rememberMe` and call `/2sv/trust` after
verification. Web also sends `extended_login` during its token exchange.

Apple Account now captures its own `X-Apple-TwoSV-Trust-Token`, encrypts it with
its independent session, and includes it in `trustTokens` on a subsequent
same-account, same-region login. A failed trust request is reported explicitly.
Existing connections stay active; older Account sessions acquire this newly
persisted token during the next normal login, without a forced reauthentication.

Automatic Web expiry retains only its browser trust token, account/region and
stable client ID, marking service authentication inactive. Expired service
tokens, cookies and service identifiers are discarded. The next explicit
same-account, same-region login may reuse browser trust. Explicit logout removes
it. HME directory authorization failures no longer erase an otherwise validated
Web login. These changes preserve Apple-issued trust; Apple still determines
whether another verification is required.
