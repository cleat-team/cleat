package notifications

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The cursor of GET /webhooks (cleat#4547).
//
// It follows the client-visible rules of the audit-log events cursor (cleat#4543): the response header
// X-Next-Cursor, present only when a further row exists, and an empty `cursor=` meaning "not given". The
// hash idea, a check that the cursor belongs to the listing it is sent with, is that of
// cmd/cleat-worker/workflow_list_cursor.go (a `package main` file that cannot be imported). The hash is a
// consistency check, not a credential: the tenant is also pinned by the query itself.
const (
	hdrWebhookNextCursor    = "X-Next-Cursor"
	webhookListCursorPrefix = "w1"
	webhookListDefaultLimit = 100
	webhookListMaxLimit     = 1000
)

type webhookListPosition struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

var (
	errWebhookCursorMalformed = errors.New("cursor is not one this server issued: pass the X-Next-Cursor of the previous page unchanged")
	errWebhookCursorOtherList = errors.New("cursor was issued for a different listing (another tenant, name or name_prefix): start again without a cursor")
)

// webhookListHash binds a cursor to its listing: the tenant, and for each of name and name_prefix whether it
// was sent and its value. limit and cursor are left out, so the page size may change between pages.
func webhookListHash(tenant uuid.UUID, name, prefix *string) string {
	h := sha256.New()
	h.Write([]byte("tenant=" + tenant.String() + "\n"))
	for _, f := range []struct {
		k string
		v *string
	}{{"name", name}, {"name_prefix", prefix}} {
		if f.v == nil {
			h.Write([]byte(f.k + "=absent\n"))
			continue
		}
		h.Write([]byte(f.k + "=" + strconv.Itoa(len(*f.v)) + ":" + *f.v + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// encodeWebhookListCursor returns the cursor that resumes after last. The time is in nanoseconds because
// SQL Server stores DATETIMEOFFSET to 100 ns and create binds Go's time.Now(); a microsecond cursor would
// miss `created_at = $k` on such a row.
func encodeWebhookListCursor(hash string, last webhookConfigJSON) string {
	raw := webhookListCursorPrefix + ":" + strconv.FormatInt(last.CreatedAt.UnixNano(), 10) + ":" + last.ID.String() + ":" + hash
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeWebhookListCursor is never called with "" (an empty cursor is "not given").
func decodeWebhookListCursor(raw, wantHash string) (webhookListPosition, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return webhookListPosition{}, errWebhookCursorMalformed
	}
	parts := strings.Split(string(b), ":")
	if len(parts) != 4 || parts[0] != webhookListCursorPrefix || parts[3] == "" {
		return webhookListPosition{}, errWebhookCursorMalformed
	}
	nanos, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return webhookListPosition{}, errWebhookCursorMalformed
	}
	id, err := uuid.Parse(parts[2])
	if err != nil {
		return webhookListPosition{}, errWebhookCursorMalformed
	}
	if parts[3] != wantHash {
		return webhookListPosition{}, errWebhookCursorOtherList
	}
	return webhookListPosition{CreatedAt: time.Unix(0, nanos).UTC(), ID: id}, nil
}

// webhookListLimit follows the neighbouring list endpoints (plugins/auditlog/routes.go): a positive integer,
// else the default, and never more than the maximum.
func webhookListLimit(raw string) int {
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		v = webhookListDefaultLimit
	}
	return min(v, webhookListMaxLimit)
}

// likePrefixPattern turns a checked name prefix into a LIKE pattern, to be used with ESCAPE '!'. After
// validWebhookName the only wildcard left is '_'; '!' cannot occur and is escaped defensively.
func likePrefixPattern(prefix string) string {
	return strings.NewReplacer("!", "!!", "_", "!_").Replace(prefix) + "%"
}
