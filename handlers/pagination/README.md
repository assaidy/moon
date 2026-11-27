# Pagination handler

Package `pagination` parses pagination, sorting, search and cursor query
parameters into a request-scoped `Info` value and stores it in the request
context. It does not query anything itself: the application decides which
pagination policy to use.

```go
app.UseAll(pagination.New(
    pagination.WithOffset(true),
    pagination.WithLimit(true),
))
```

Parsing is opt-in. `New()` stores only the configured defaults; enable the
parameters an endpoint supports with `WithPage`, `WithLimit`, `WithOffset`,
`WithSort`, `WithCursor` and `WithSearch`. Page numbers, offsets, sorting,
search and cursors can be enabled together, so the same endpoint can support
page/limit, offset/limit or cursor/limit without a separate parser for each
style.

## Installation

```go
import "github.com/assaidy/moon/handlers/pagination"
```

## Quick start

Register the handler with the parameters you need and read the parsed values
downstream:

```go
app.UseAll(pagination.New(
    pagination.WithOffset(true),
    pagination.WithLimit(true),
))

app.MapGet("/users", func(ctx *moon.Context) error {
    info, ok := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
    if !ok {
        return moon.ErrInternalServerError
    }

    users, total, err := listUsers(ctx, info.GetLimit(), info.GetOffset(), info.GetSort())
    if err != nil {
        return err
    }

    return ctx.WriteJson(http.StatusOK, moon.Object{
        "data":   users,
        "page":   info.GetPage(),
        "limit":  info.GetLimit(),
        "offset": info.GetOffset(),
        "total":  total,
    })
})
```

With no query string, `GetPage` returns `1`, `GetLimit` returns `10` and
`GetOffset` returns `0`.

## How it works

For each request that is not skipped:

1. Seed `Info` with the configured defaults.
2. Parse every enabled parameter: search, cursor, page, limit, offset and sort.
3. Store the `*Info` under the configured context local key.
4. Continue the chain with `ctx.Next()`.

Disabled parameters are ignored entirely, so malformed values in a disabled
parameter do not cause an error. The handler fills every field on every request.
Page, offset and cursor do not exclude each other; the application chooses which
values to use. Parsing itself does not require a database, and no total count or
next page is computed.

A malformed value in an enabled parameter is rejected with `400 Bad Request`
(`moon.ErrBadRequest`) and the error detail names the offending parameter. The
rest of the chain does not run for a rejected request.

## Query parameters

All parameters are disabled by default. The keys have defaults, but a parameter
is only read after it is enabled:

| Query key | Enabled with | Default | Accepted values |
| --- | --- | --- | --- |
| `page` | `WithPage(true)` | `1` | A positive integer. |
| `limit` | `WithLimit(true)` | `10` | An integer between `minLimit` and `maxLimit` (default `1` to `100`). |
| `offset` | `WithOffset(true)` | `0` | A non-negative integer. |
| `sort` | `WithSort(true)` | none | Comma-separated sort keys, each with an optional `+` or `-` prefix. |
| `cursor` | `WithCursor(true)` | none | A URL-safe base64-encoded JSON value. |
| `search` | `WithSearch(true)` | `""` | Any string, passed through as sent. |

Every key can be renamed with its `With*QueryKey` option. Empty keys are
rejected, so a key option cannot be used to disable a parameter; use the boolean
option instead.

### Page, limit and offset

Enable only the style an endpoint supports:

```go
// Page/limit
pagination.New(
    pagination.WithPage(true),
    pagination.WithLimit(true),
)

// Offset/limit
pagination.New(
    pagination.WithOffset(true),
    pagination.WithLimit(true),
)
```

`page` and `offset` are parsed independently; the handler does not derive one from
the other. If an endpoint uses page numbers, use `ComputeOffset`:

```go
offset := info.ComputeOffset()
```

`ComputeOffset` calculates `(page-1)*limit` and saturates at the maximum `int`
instead of overflowing. If the endpoint uses offsets, ignore `GetPage`. Mixing
both policies on the same endpoint is possible but usually confusing to clients.

`limit` always has a positive maximum. The default range is `1` to `100`; raise
`maxLimit` deliberately for endpoints that need larger pages. Values outside the
range are rejected by default, so clients learn that their request was not
honored. Enable `WithClampLimit` if you would rather clamp them to the nearest
allowed value. The minimum cannot be zero, because allowing it leads to
unnecessary database work and invites abuse.

### Sorting

Sorting is disabled by default. Enable it and provide an allowlist:

```go
app.UseAll(pagination.New(
    pagination.WithSort(true),
    pagination.WithAllowedSortKeys([]string{"created_at", "name", "id"}),
))
```

The syntax is:

| Query | Result |
| --- | --- |
| `?sort=name` | `name` ascending. |
| `?sort=+name` | `name` ascending. |
| `?sort=-name` | `name` descending. |
| `?sort=-created_at,name` | `created_at` descending, then `name` ascending. |
| `?sort=name&sort=-id` | `name` ascending, then `id` descending. |

A literal `+` in a query value is decoded as a space, so clients that want an
explicit ascending sign must send `%2B` (`?sort=%2Bname`). Omitting the sign is
the usual way to request ascending order.

Keys are trimmed and compared case sensitively against the allowlist. A key that
is not listed, an empty key, a bare sign, or an empty comma segment is rejected
with `400` and a detail such as `sort key "password" is not allowed`.

By default, a request may contain at most as many distinct sort keys as the
allowlist has entries. Use `WithMaxSortKeys` to allow fewer:

```go
app.UseAll(pagination.New(
    pagination.WithSort(true),
    pagination.WithAllowedSortKeys([]string{"created_at", "name", "id"}),
    pagination.WithMaxSortKeys(2),
))
```

Duplicate criteria for the same key count once toward the limit, so
`?sort=name,-name` uses one distinct key. `WithMaxSortKeys(0)` rejects every sort
query while still allowing a default sort. The maximum cannot exceed the number
of allowed keys.

When the sort query parameter is absent, the configured default sort is used (see
[`WithDefaultSort`](#withdefaultsort)). When it is present, it replaces the
default sort completely, even if the values are invalid.

Read the parsed criteria with `GetSort` and map keys to trusted column names:

```go
var sortColumns = map[string]string{
    "created_at": "users.created_at",
    "name":       "users.name",
    "id":         "users.id",
}

app.MapGet("/users", func(ctx *moon.Context) error {
    info, ok := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
    moon.Assert(ok)

    orderBy := make([]string, 0, len(info.GetSort()))
    for _, s := range info.GetSort() {
        column, ok := sortColumns[s.Key]
        moon.Assert(ok)

        direction := "ASC"
        if s.Order == pagination.OrderDescending {
            direction = "DESC"
        }
        orderBy = append(orderBy, column+" "+direction)
    }

    users, err := listUsers(ctx, info.GetLimit(), info.GetOffset(), orderBy)
    if err != nil {
        return err
    }
    return ctx.WriteJson(http.StatusOK, users)
})
```

The handler validates keys against `WithAllowedSortKeys`, but the example still
maps them to known column names instead of using `s.Key` directly in SQL. Keep
the allowlist and `sortColumns` in sync; a key missing from the map indicates a
configuration mistake.

### Cursor

Enable cursor parsing to read the cursor query parameter:

```go
app.UseAll(pagination.New(
    pagination.WithCursor(true),
    pagination.WithLimit(true),
))
```

The cursor query parameter is decoded from URL-safe base64 and validated as
JSON:

```text
?cursor=eyJpZCI6NDJ9
```

A missing cursor means there is no cursor, and `GetCursor` returns `""`. An
invalid cursor is rejected with `400` and the detail
`cursor must be a valid base64-encoded JSON value`.

The cursor format is defined by `EncodeCursor` and `DecodeCursor`, so use those
functions instead of hand-encoding or hand-decoding cursors. The handler uses the
same decoder to validate the cursor query, but only stores the raw query value.
It does not inspect the contents. Cursors are client-controlled and must be
treated as input, not as trusted state.

### Search

Enable search to pass a free-form search value through to the application:

```go
app.UseAll(pagination.New(
    pagination.WithSearch(true),
))
```

`?search=alice` makes `GetSearch` return `"alice"`. The value is stored exactly
as decoded from the query string; the handler does not trim it, validate it or
interpret it. A missing or empty search returns `""`. Rename the key with
`WithSearchQueryKey("q")`.

The handler only parses the value. Escaping, filtering, full-text query syntax
and authorization remain the application's responsibility.

## Reading values

Read `*Info` from the context local:

```go
info, ok := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
```

When the handler is skipped, nothing is stored and `ok` is false.

| Method | Returns |
| --- | --- |
| `GetPage() int` | Parsed page, or the default. |
| `GetLimit() int` | Parsed limit, or the default. |
| `GetOffset() int` | Parsed offset query value, or the default. |
| `ComputeOffset() int` | Offset for page-based pagination: `(page-1)*limit`. |
| `GetSort() []Sort` | Parsed sort criteria, or the default sort. |
| `GetCursor() string` | Raw cursor query value, or `""`. |
| `GetSearch() string` | Raw search query value, or `""`. |

Cursor helpers:

| Function | Description |
| --- | --- |
| `EncodeCursor(any) ([]byte, error)` | Encodes a JSON-serializable value as an opaque cursor. |
| `DecodeCursor([]byte, any) error` | Decodes a cursor into a destination pointer. |

### Returning a next cursor

After fetching one row more than the limit, build the next cursor from the last
returned row:

```go
type userCursor struct {
    ID int `json:"id"`
}

app.MapGet("/users", func(ctx *moon.Context) error {
    info, ok := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
    moon.Assert(ok)

    var cursor userCursor
    if raw := info.GetCursor(); raw != "" {
        if err := pagination.DecodeCursor([]byte(raw), &cursor); err != nil {
            return err
        }
    }

    limit := info.GetLimit()
    users, err := listUsersAfter(ctx, cursor.ID, limit+1)
    if err != nil {
        return err
    }

    var nextCursor string
    if len(users) > limit {
        users = users[:limit]
        encoded, err := pagination.EncodeCursor(userCursor{ID: users[len(users)-1].ID})
        if err != nil {
            return err
        }
        nextCursor = string(encoded)
    }

    return ctx.WriteJson(http.StatusOK, moon.Object{
        "data":        users,
        "next_cursor": nextCursor,
    })
})
```

`EncodeCursor` accepts any value that can be encoded as JSON and returns the
cursor as URL-safe base64 bytes. Convert the result to `string` when writing it
to a JSON response or query parameter.

`DecodeCursor` takes those cursor bytes and a destination pointer. It returns an
error when the input is not valid URL-safe base64, does not contain valid JSON,
or does not match the destination type. Pass `[]byte(info.GetCursor())` to decode
the request cursor.

A non-empty next cursor signals that another page exists. Use
`nextCursor != ""` if your response needs a boolean field.

When decoding into `map[string]any` or `any`, JSON numbers decode as `float64`.
Decode into a typed struct or pointer instead when you want concrete numeric
types, and validate that required fields are present before using the cursor.

## Configuration

All options are passed to `pagination.New`.

| Option | Default | Description |
| --- | --- | --- |
| `WithSkip(func(*moon.Context) bool)` | `nil` | Requests for which the predicate returns true bypass parsing. |
| `WithPage(bool)` | `false` | Enables page parsing. |
| `WithPageQueryKey(string)` | `"page"` | Query key carrying the page. Trimmed; empty panics. |
| `WithDefaultPage(int)` | `1` | Page used when page parsing is disabled or the key is absent. Must be positive. |
| `WithLimit(bool)` | `false` | Enables limit parsing. |
| `WithLimitQueryKey(string)` | `"limit"` | Query key carrying the limit. Trimmed; empty panics. |
| `WithDefaultLimit(int)` | `10` | Limit used when limit parsing is disabled or the key is absent. Must be positive. |
| `WithMinLimit(int)` | `1` | Smallest accepted limit. Must be positive. |
| `WithMaxLimit(int)` | `100` | Largest accepted limit. Must be positive. |
| `WithClampLimit(bool)` | `false` | Clamps out-of-range limits instead of rejecting them. |
| `WithOffset(bool)` | `false` | Enables offset parsing. |
| `WithOffsetQueryKey(string)` | `"offset"` | Query key carrying the offset. Trimmed; empty panics. |
| `WithDefaultOffset(int)` | `0` | Offset used when offset parsing is disabled or the key is absent. Must be non-negative. |
| `WithSort(bool)` | `false` | Enables sort parsing. |
| `WithSortQueryKey(string)` | `"sort"` | Query key carrying sort criteria. Trimmed; empty panics. |
| `WithDefaultSort([]Sort)` | `nil` | Sort used when sort parsing is disabled or the sort query is absent. Keys must be allowed. |
| `WithAllowedSortKeys([]string)` | `nil` | Keys accepted in the sort query. Empty allows none. |
| `WithMaxSortKeys(int)` | number of allowed keys | Maximum distinct keys in one sort query. Zero rejects query sorts; cannot exceed the allowlist. |
| `WithCursor(bool)` | `false` | Enables cursor parsing. |
| `WithCursorQueryKey(string)` | `"cursor"` | Query key carrying the cursor. Trimmed; empty panics. |
| `WithSearch(bool)` | `false` | Enables search parsing. |
| `WithSearchQueryKey(string)` | `"search"` | Query key carrying the search value. Trimmed; empty panics. |
| `WithLocalKey(string)` | `DefaultLocalKey` | Context local key holding `*Info`. Used as-is; empty panics. |

`New` panics when a query key is empty, when the default limit is outside
`[minLimit, maxLimit]`, when a default sort key is not listed in
`WithAllowedSortKeys`, or when `WithMaxSortKeys` is greater than the number of
allowed sort keys.

### `WithSkip`

```go
pagination.WithSkip(func(ctx *moon.Context) bool {
    return ctx.GetMethod() != http.MethodGet
})
```

A skipped request runs the chain with no parsing and no `Info` in the context.
The predicate runs once per request, before any parsing.

Default: `nil`.

### Enabling parameters

```go
app.UseAll(pagination.New(
    pagination.WithPage(true),
    pagination.WithLimit(true),
    pagination.WithOffset(true),
    pagination.WithSort(true),
    pagination.WithCursor(true),
    pagination.WithSearch(true),
))
```

Each boolean option enables one query parameter. All are `false` by default, so
`New()` ignores every query parameter and stores only the configured defaults.
Disabling a parameter makes the handler ignore it entirely, even when its value
is malformed.

### Query key options

```go
app.UseAll(pagination.New(
    pagination.WithPage(true),
    pagination.WithPageQueryKey("p"),
    pagination.WithLimit(true),
    pagination.WithLimitQueryKey("size"),
    pagination.WithOffset(true),
    pagination.WithOffsetQueryKey("start"),
    pagination.WithSort(true),
    pagination.WithSortQueryKey("order"),
    pagination.WithCursor(true),
    pagination.WithCursorQueryKey("token"),
    pagination.WithSearch(true),
    pagination.WithSearchQueryKey("q"),
))
```

`WithPageQueryKey`, `WithLimitQueryKey`, `WithOffsetQueryKey`,
`WithSortQueryKey`, `WithCursorQueryKey` and `WithSearchQueryKey` trim
surrounding whitespace and panic on an empty key. They only rename the key; the
corresponding boolean option still controls whether the parameter is parsed.

### `WithDefaultPage`, `WithDefaultLimit`, `WithDefaultOffset`

```go
app.UseAll(pagination.New(
    pagination.WithPage(true),
    pagination.WithDefaultPage(1),
    pagination.WithLimit(true),
    pagination.WithDefaultLimit(25),
    pagination.WithOffset(true),
    pagination.WithDefaultOffset(0),
))
```

These set the values used when the corresponding parameter is disabled or absent.
The page and limit must be positive; the offset must be non-negative. A default
limit must also be between `WithMinLimit` and `WithMaxLimit`.

Defaults do not change validation: a query parameter that is enabled and present
must still be valid. `WithClampLimit` only changes how integer limits outside the
accepted range are handled.

### `WithMinLimit` and `WithMaxLimit`

```go
app.UseAll(pagination.New(
    pagination.WithLimit(true),
    pagination.WithMinLimit(1),
    pagination.WithMaxLimit(200),
    pagination.WithDefaultLimit(50),
))
```

These set the accepted limit range, inclusive. Both must be positive and must
contain the default limit. By default, a request outside the range gets `400`
with the range in the detail.

Use `WithClampLimit(true)` to clamp out-of-range limits to the nearest allowed
value instead:

```go
app.UseAll(pagination.New(
    pagination.WithLimit(true),
    pagination.WithClampLimit(true),
    pagination.WithMinLimit(1),
    pagination.WithMaxLimit(200),
    pagination.WithDefaultLimit(50),
))
```

With clamping enabled, `limit=0` becomes `1` and `limit=999` becomes `200`. Values
that are not integers are still rejected with `400`; clamping applies only to
integer limits outside the range.

Choose a maximum that fits your endpoint; do not use a large arbitrary maximum,
as that turns a pagination endpoint into a way to request an arbitrarily large
result set. The minimum cannot be zero, because a zero limit leads to unnecessary
database calls and can be abused.

### `WithDefaultSort`

```go
app.UseAll(pagination.New(
    pagination.WithSort(true),
    pagination.WithAllowedSortKeys([]string{"created_at", "name", "id"}),
    pagination.WithDefaultSort([]pagination.Sort{
        {Key: "created_at", Order: pagination.OrderDescending},
        {Key: "id"},
    }),
))
```

The default sort is used when sort parsing is disabled or the sort query
parameter is absent. Keys and orders are trimmed and lowercased; an empty order
becomes `asc`. Valid orders are `pagination.OrderAscending` (`"asc"`) and
`pagination.OrderDescending` (`"desc"`); anything else panics.

When the same key appears more than once in the default sort, the last order wins
and the key keeps its first position.

Every default key must also appear in `WithAllowedSortKeys`, otherwise `New`
panics. This keeps the default consistent with the keys the endpoint exposes.

Default: `nil`.

### `WithAllowedSortKeys`

```go
pagination.WithAllowedSortKeys([]string{"created_at", "name", "id"})
```

Keys are trimmed and compared case sensitively. An empty key panics. An empty
list allows no sort query, so any sort value is rejected. The number of allowed
keys is also the default for `WithMaxSortKeys`.

Use the allow list as a mapping boundary: do not interpolate client-supplied keys
into SQL directly. Map allowed keys to known column names or query fragments.

Default: `nil` (no key is allowed).

### `WithMaxSortKeys`

```go
pagination.New(
    pagination.WithSort(true),
    pagination.WithAllowedSortKeys([]string{"created_at", "name", "id"}),
    pagination.WithMaxSortKeys(2),
)
```

Limits how many distinct keys one sort query may contain. Repeated criteria for
the same key count once. A value of `0` rejects every sort query but still allows
`WithDefaultSort` to provide an order. A negative value panics, and a value
greater than the number of allowed keys makes `New` panic.

Default: the number of keys passed to `WithAllowedSortKeys`.

### `WithCursorQueryKey`

```go
pagination.New(
    pagination.WithCursor(true),
    pagination.WithCursorQueryKey("token"),
)
```

Sets the query key carrying the cursor. Surrounding whitespace is trimmed; an
empty key panics.

Default: `"cursor"`.

### `WithSearchQueryKey`

```go
pagination.New(
    pagination.WithSearch(true),
    pagination.WithSearchQueryKey("q"),
)
```

Sets the query key carrying the search value. Surrounding whitespace is trimmed;
an empty key panics.

Default: `"search"`.

### `WithLocalKey`

```go
h := pagination.New(
    pagination.WithLocalKey("app.pagination"),
)
app.UseAll(h)

info, _ := ctx.GetLocal[*pagination.Info]("app.pagination")
```

Sets the context local key. The key is used as-is, including surrounding
whitespace; an empty key panics.

Default: `pagination.DefaultLocalKey`.

## Examples

### Page and limit

```go
app.UseAll(pagination.New(
    pagination.WithPage(true),
    pagination.WithLimit(true),
))

app.MapGet("/posts", func(ctx *moon.Context) error {
    info, _ := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
    offset := info.ComputeOffset()
    posts, err := listPosts(ctx, offset, info.GetLimit())
    if err != nil {
        return err
    }
    return ctx.WriteJson(http.StatusOK, posts)
})
```

### Offset and limit

```go
app.UseAll(pagination.New(
    pagination.WithOffset(true),
    pagination.WithLimit(true),
))

app.MapGet("/posts", func(ctx *moon.Context) error {
    info, _ := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)
    posts, err := listPosts(ctx, info.GetOffset(), info.GetLimit())
    if err != nil {
        return err
    }
    return ctx.WriteJson(http.StatusOK, posts)
})
```

### Sortable and searchable list

```go
app.UseAll(pagination.New(
    pagination.WithLimit(true),
    pagination.WithOffset(true),
    pagination.WithSort(true),
    pagination.WithAllowedSortKeys([]string{"created_at", "title", "id"}),
    pagination.WithMaxSortKeys(2),
    pagination.WithDefaultSort([]pagination.Sort{
        {Key: "created_at", Order: pagination.OrderDescending},
    }),
    pagination.WithSearch(true),
))
```

Requests such as `?sort=-created_at,title&limit=20&search=go` produce two sort
criteria and the search value `go`.

### Cursor pagination

```go
type eventCursor struct {
    ID int `json:"id"`
}

app.UseAll(pagination.New(
    pagination.WithCursor(true),
    pagination.WithLimit(true),
))

app.MapGet("/events", func(ctx *moon.Context) error {
    info, _ := ctx.GetLocal[*pagination.Info](pagination.DefaultLocalKey)

    var cursor eventCursor
    if raw := info.GetCursor(); raw != "" {
        if err := pagination.DecodeCursor([]byte(raw), &cursor); err != nil {
            return err
        }
    }

    limit := info.GetLimit()
    events, err := listEventsAfter(ctx, cursor.ID, limit+1)
    if err != nil {
        return err
    }

    var nextCursor string
    if len(events) > limit {
        events = events[:limit]
        encoded, err := pagination.EncodeCursor(eventCursor{
            ID: events[len(events)-1].ID,
        })
        if err != nil {
            return err
        }
        nextCursor = string(encoded)
    }

    return ctx.WriteJson(http.StatusOK, moon.Object{
        "data":        events,
        "next_cursor": nextCursor,
    })
})
```

### Custom query keys

```go
app.UseAll(pagination.New(
    pagination.WithPage(true),
    pagination.WithPageQueryKey("p"),
    pagination.WithLimit(true),
    pagination.WithLimitQueryKey("size"),
    pagination.WithSort(true),
    pagination.WithSortQueryKey("order"),
    pagination.WithAllowedSortKeys([]string{"id", "name"}),
    pagination.WithCursor(true),
    pagination.WithCursorQueryKey("after"),
    pagination.WithSearch(true),
    pagination.WithSearchQueryKey("q"),
))
```

### Route-specific pagination

```go
app.MapGet("/search", search,
    moon.WithMiddlewares(pagination.New(
        pagination.WithSearch(true),
    )),
)
```

Only `/search` parses search parameters. Other routes are unaffected.

### Skipping non-list endpoints

```go
app.UseAll(pagination.New(
    pagination.WithSkip(func(ctx *moon.Context) bool {
        return ctx.GetMethod() != http.MethodGet
    }),
))
```

## Security notes

- **Enable only what you use.** Disabled parameters are ignored, so keep them
  off on endpoints that do not need them.
- **Cap the limit.** Keep `WithMaxLimit` small enough that a single request
  cannot load an arbitrarily large result set. By default, out-of-range limits
  are rejected; `WithClampLimit` clamps them to the allowed range instead.
- **Allowlist sort keys.** Map allowed keys to known column names; never
  concatenate a client-supplied key into SQL. Keys are case sensitive and only
  the configured list is accepted. Use `WithMaxSortKeys` to cap how many keys a
  client can request.
- **Treat search as untrusted input.** The handler passes search through
  verbatim. Escape it for the target query language and apply authorization
  filters separately.
- **Treat cursors as untrusted input.** A cursor is base64-encoded JSON, not a
  signed token. Clients can decode, change and re-encode it.
- **Do not put secrets in cursors.** The contents are readable by the client.
  If cursor integrity or confidentiality matters, sign or encrypt the payload in
  your application rather than relying on the base64 encoding.
- **Validate cursor contents.** Check expected keys and types before using cursor
  values. Missing keys, `nil` values and wrong types are not rejected by the
  handler.
- **Pagination is not authorization.** A valid page, offset, sort, search or
  cursor does not grant access. Keep ownership and permission filters in every
  query.
- **Prefer keyset pagination for large offsets.** Large `offset` values can be
  expensive for the database and reveal how much data exists.
- **Rate-limit expensive queries.** Parsing is cheap, but large sorts, searches
  and deep offsets may not be. Apply normal request limits to list endpoints.

## API reference

```go
const (
    OrderAscending  = "asc"
    OrderDescending = "desc"

    DefaultLocalKey = "moon.handlers.pagination.local_key"
)

func New(options ...Option) moon.Handler

func EncodeCursor(v any) ([]byte, error)
func DecodeCursor(raw []byte, v any) error

type Option func(*options)

type Sort struct {
    Key   string
    Order string
}

type Info struct { /* ... */ }

func (i *Info) GetPage() int
func (i *Info) GetLimit() int
func (i *Info) GetOffset() int
func (i *Info) ComputeOffset() int
func (i *Info) GetSort() []Sort
func (i *Info) GetCursor() string
func (i *Info) GetSearch() string
```

Options:

```go
func WithSkip(f func(ctx *moon.Context) bool) Option
func WithPage(b bool) Option
func WithPageQueryKey(s string) Option
func WithDefaultPage(i int) Option
func WithLimit(b bool) Option
func WithLimitQueryKey(s string) Option
func WithDefaultLimit(i int) Option
func WithMinLimit(i int) Option
func WithMaxLimit(i int) Option
func WithClampLimit(b bool) Option
func WithOffset(b bool) Option
func WithOffsetQueryKey(s string) Option
func WithDefaultOffset(i int) Option
func WithSort(b bool) Option
func WithSortQueryKey(s string) Option
func WithDefaultSort(s []Sort) Option
func WithAllowedSortKeys(keys []string) Option
func WithMaxSortKeys(i int) Option
func WithCursor(b bool) Option
func WithCursorQueryKey(s string) Option
func WithSearch(b bool) Option
func WithSearchQueryKey(s string) Option
func WithLocalKey(s string) Option
```

## Limitations

- The handler only parses query parameters. It does not run queries, count
  results, generate next/previous links or produce an envelope.
- Every parameter is disabled until enabled. Disabled parameters are ignored
  entirely; their getters return the configured defaults.
- Page and offset are independent; no conversion is performed.
- Page, offset and cursor may be supplied together. Enforcing a single policy is
  left to the application.
- Sorting requires both `WithSort(true)` and `WithAllowedSortKeys`.
- Sort keys are compared case sensitively and are not normalized beyond trimming.
- Duplicate keys in a request sort are kept as separate criteria. Only
  `WithDefaultSort` collapses duplicates. Duplicates count once toward
  `WithMaxSortKeys`.
- Search is stored verbatim and is not trimmed, validated or interpreted.
- The cursor is padded URL-safe base64 over JSON. It is not versioned, signed,
  encrypted or checked for content.
- Decoding a cursor into `map[string]any` or `any` yields `float64` for numbers.
  Decode into a typed struct or pointer for concrete numeric types.
- Integer parsing uses the platform `int`, so values beyond its range are
  rejected as malformed.
- The handler does not generate `Link` headers, total counts or ETags.
