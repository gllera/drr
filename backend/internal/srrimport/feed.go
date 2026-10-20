package srrimport

// FeedPublic is the reader-facing half of a feed: exactly what the manifest
// publishes. tag:feed_split.go:30-55
type FeedPublic struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	// Watermark is the max published unix-second ever seen across fetches.
	Watermark  int64  `json:"wm,omitzero"`
	FetchError string `json:"ferr,omitempty"`
	// LastOK / FailStreak / LastNew are the per-feed fetch-health vitals.
	LastOK     int64  `json:"last_ok,omitzero"`
	FailStreak int    `json:"fail_streak,omitzero"`
	LastNew    int64  `json:"last_new,omitzero"`
	Tag        string `json:"tag,omitempty"`
	// NoTitle marks a titleless microblog-style feed.
	NoTitle bool `json:"nt,omitzero"`
	// ExpireDays is the retention window in days (0 = keep forever).
	ExpireDays   int   `json:"exp,omitzero"`
	Expired      int   `json:"xp,omitzero"`
	TotalArt     int   `json:"total_art"`
	AddIdx       int   `json:"add_idx"`
	ContentBytes int64 `json:"cb,omitzero"`
	AssetBytes   int64 `json:"ab,omitzero"`
}

// FeedConfig is the backend-only half of a feed, in config.gz.
// tag:feed_split.go:62-74
type FeedConfig struct {
	Recipe string   `json:"recipe,omitempty"`
	Ingest string   `json:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty"`
	// Secrets is the feed-level secret-scope grant.
	Secrets []string `json:"secrets,omitempty"`
	// DedupDays / DedupTitle tune the persistent seen pool per feed.
	DedupDays  int  `json:"dd,omitzero"`
	DedupTitle bool `json:"dt,omitzero"`
}
