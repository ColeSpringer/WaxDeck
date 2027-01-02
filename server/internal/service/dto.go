package service

import "time"

// The service returns plain DTOs so the API layer never touches WaxBin
// types: the API layer may not import waxbin (cmd/importlint holds the
// rule), and these types are what cross that boundary.

// ItemSummary is the compact list-row shape. Virtual marks a track
// carved out of a shared source file by a cue sheet: it plays a
// window, and its original bytes are the whole backing rip, which
// surfaces that serve originals must account for.
//
// ArtistPID and AlbumPID are the entity handles behind the display
// text, so a client can group and link by identity: two artists with
// the same name are two entities, and an album title alone is not a
// location. Each is empty when the entity is absent, and AlbumPID is
// track-only - an episode's or a book's Album is a show or series
// title with no album entity behind it.
//
// TrackNo and DiscNo ride the summary rather than the detail because a
// listing is where they are needed: an items page arrives in the
// catalog's own stable order, and these are what sort a release back
// into itself without a fetch per row.
//
// SortKey and ArtistSortKey are the collation keys the catalog files the
// title and the artist (a book's author) under, each empty when there
// is none: what a client sorting its own copy of a listing orders by.
// ArtistSort is the artist's sort spelling as a file or an edit states
// it, empty when none, and is no key.
type ItemSummary struct {
	PID        string
	MediaType  string
	Title      string
	Artist     string
	Album      string
	ArtistPID  string
	AlbumPID   string
	ShowPID    string // an episode's show; empty for any other kind
	TrackNo    int
	DiscNo     int
	SortKey    string
	ArtistSort string
	// AlbumArtist and AlbumArtistPID are a track's stated album artist,
	// both empty when it states none: the catalog then answers the
	// track's own artist, which is not the album's.
	AlbumArtist    string
	AlbumArtistPID string
	// ArtistKey and AlbumArtistKey are the catalog's keys for the two
	// names, a track's alone: one artist's whatever the spelling.
	ArtistKey      string
	AlbumArtistKey string
	DurationMS     int64
	Virtual        bool
	// Trimmed is a track with a start and an end somebody gave it. It and
	// Virtual are what playsSpan answers for, in SpanStartMS and SpanEndMS,
	// the window in the file with its end closed.
	Trimmed     bool
	SpanStartMS int64
	SpanEndMS   int64
	// AdvisoryFlagged is a track that says it is explicit, or an episode
	// flagged by its feed or its show's. Never a book.
	AdvisoryFlagged bool
	ArtistSortKey   string
	// ArtHash is the version of the item's cover, empty when it has none.
	ArtHash string
}

// ItemDetail is the full single-item shape.
type ItemDetail struct {
	ItemSummary
	Genres []string
	Year   int
	// BPM is the track's stated tempo, whole; 0 for an item carrying
	// none, which is most of them.
	BPM        int
	Codec      string
	Container  string
	SampleRate int
	Bitrate    int
	AddedAt    time.Time
	// Copies counts the copies the item holds beside its own files, in
	// libraries the caller may see.
	Copies int
	// MBID and ISRC are the recording's own identifiers, empty for the
	// items carrying neither, which is most of an untagged library.
	MBID      string
	ISRC      string
	ArtSource ArtSourceDTO
	// TrackTotal and DiscTotal are the counts a file states beside its
	// track and disc numbers, and PartTotal the parts a book's file says
	// it has; each is 0 when none is stated.
	TrackTotal int
	DiscTotal  int
	PartTotal  int
	// Advisory is what a track or an episode says of its words, as
	// TrackFacts has it.
	Advisory string
}

// AlbumDetail is one album entity's identity and counts. Everything
// after ReleaseGroupPID is edition-scoped and lives nowhere else in the
// API: the item row carries what the file is, this carries what the
// release is.
type AlbumDetail struct {
	PID   string
	Title string
	// Artist and ArtistPID are the primary artist of the album's release
	// group, both set or neither. ArtistKey is ItemSummary's, of Artist,
	// and ArtistAliasKeys those of the artist's other names.
	Artist          string
	ArtistPID       string
	ArtistKey       string
	ArtistAliasKeys []string
	SortKey         string
	MBID            string
	Year            int
	ReleaseGroupPID string
	Barcode         string
	Label           string
	CatalogNumber   string
	Media           string
	Country         string
	// ReleaseType is the type of the album's release group, empty for none
	// and for an "album" nobody set.
	ReleaseType string
	// Genres are those of the album's tracks, most-held first, and
	// TrackCount the tracks they are counted over: the ones the caller sees.
	Genres     []AlbumGenre
	TrackCount int
	// MayCurate reports whether the caller may change the album's own
	// facts and its tracks' genres ([Ingest.MayCurateAlbum]).
	MayCurate bool
	// MayFill reports whether [Ingest.FillAlbum] has a release to look up
	// for the caller.
	MayFill         bool
	ItemCount       int
	TotalDurationMS int64
	ArtSource       ArtSourceDTO
	// ArtHash is the version of the album's cover, empty for none.
	ArtHash string
}

// AlbumGenre is one genre of an album and how many of its tracks hold it.
type AlbumGenre struct {
	Name       string
	TrackCount int
}

// Page is one keyset page of items.
type Page struct {
	Items []ItemSummary
	Next  string
}

// SearchHit is one ranked search result. Exact marks an artist or album
// whose own name is the query.
type SearchHit struct {
	PID      string
	Kind     string
	Title    string
	Subtitle string
	Exact    bool
	// ArtHash is the version of the hit's cover, empty for none.
	ArtHash string
}

// SearchResults groups hits by kind.
type SearchResults struct {
	Query     string
	Artists   []SearchHit
	Authors   []SearchHit
	Narrators []SearchHit
	Series    []SearchHit
	Albums    []SearchHit
	Tracks    []SearchHit
	Books     []SearchHit
	Podcasts  []SearchHit
	Episodes  []SearchHit
	Truncated bool
}

// Job mirrors a catalog job for the API. A finished one carries what it
// did, by kind: at most one of Scan, Analyze, Enrich, Organize, SetKind
// and RemoveRoot is set.
type Job struct {
	PID        string
	Kind       string
	State      string
	Progress   float64
	Message    string
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
	Scan       *ScanTallyDTO
	Analyze    *AnalyzeTallyDTO
	Enrich     *EnrichmentLastRunDTO
	Organize   *OrganizeTallyDTO
	SetKind    *KindTallyDTO
	RemoveRoot *RemoveRootTallyDTO
	Unfold     *UnfoldTallyDTO
	// Target is what a targeted job ran on; nil for a whole pass.
	Target *JobTargetDTO
	// Cancelable says a cancel would stop the running job now;
	// CancelRequested that one was asked for and it is winding down.
	Cancelable, CancelRequested bool
	// ErrorCode and ErrorReason are the catalog's class and reason of the
	// error that ended a failed or canceled job.
	ErrorCode, ErrorReason string
}

// JobTargetDTO names a targeted job's target: its type (item, artist,
// release_group, album, library, trash), prefixed pid, and name if known.
type JobTargetDTO struct {
	Type string
	PID  string
	Name string
}

// ScanTallyDTO is what a scan did, in files: AudioFiles is Created,
// Updated, SidecarsUpdated, Copies, Unchanged and Errored together, and
// FilesSeen is AudioFiles and Skipped. Relinked and Reread count among
// those, Missing counts items, Promoted and Dropped gone files' rows,
// WalkErrors the entries the walk could not read, which no file count
// holds, and Links the links below a root it did not follow.
type ScanTallyDTO struct {
	FilesSeen, AudioFiles, Created, Updated, SidecarsUpdated, Copies, Unchanged, Errored int
	Relinked, Reread, Missing, Promoted, Dropped, Skipped, WalkErrors, Links             int
	RootUnreachable, SubPathGone                                                         bool
	// RootReason says why a run's folder was out of reach (gone,
	// no-answer, unreadable or empty), and MissingHeld counts the known
	// files it did not find and kept listed.
	RootReason  string
	MissingHeld int
	// Runs is each library's own part of the scan, named from the root
	// table, and RootsUnreachable names those whose folder it could not
	// reach; administrators only.
	Runs             []ScanRunDTO
	RootsUnreachable []string
}

// ScanRunDTO is one library's part of a scan: its prefixed pid, and its
// name in the root table (empty for a library since removed).
type ScanRunDTO struct {
	LibraryPID, Library string
	ScanTallyDTO
}

// AnalyzeTallyDTO is what an analyze pass did, in files. Fingerprint
// fallbacks are files fpcalc could not read, fingerprinted the pure-Go
// way instead (which groups apart from fpcalc's); partial reads are
// fpcalc reads kept although they ended in an error, their fingerprint
// covering the span analyzed.
type AnalyzeTallyDTO struct {
	Analyzed, LoudnessMeasured, MeasureFailed, Skipped, Errored int
	FingerprintFallbacks, FingerprintPartialReads               int
}

// RemoveRootTallyDTO is what removing a library did: the files the
// catalog let go of, which stay on disk, the items left with no file and
// archived until the folder is added again, and its trash entries
// dropped, their files staying in its trash folder.
type RemoveRootTallyDTO struct {
	FilesDetached, ItemsArchived, TrashRowsDropped int
}

// UnfoldTallyDTO is what an unfold did: the folds it forgot, the items
// whose file it read again, and those whose file it could not read
// (offline, missing or unreadable), which stay under the entity.
type UnfoldTallyDTO struct {
	Folds, Reread, Skipped int
}

// OrganizeTallyDTO is what an organize run, or an undo of one, did under
// Profile: Held counts among Skipped, and DirsPruned the folders its moves
// emptied and removed.
type OrganizeTallyDTO struct {
	Profile                                string
	Moved, Skipped, Errored, SidecarsMoved int
	Held, DirsPruned                       int
}

// ArtBlob is resolved artwork. SourceHash identifies the source image
// the bytes derive from; combined with the requested size it makes a
// stable cache validator. Source carries where the answering level's
// picture came from, which the art endpoint reports as headers.
type ArtBlob struct {
	Bytes      []byte
	MimeType   string
	SourceHash string
	Source     ArtSourceDTO
	// Width and Height are the pixel dimensions of what is being served:
	// a thumbnail's own, or the source's for an unscaled answer. Both
	// zero means nothing here could measure the picture, which is the
	// one case a resolve hands back bytes it could not scale.
	Width  int
	Height int
	// Box is the ladder rung this resolve answered at: the requested
	// size rounded up (waxbin/art.Rung), or 0 when no size was asked
	// for. Every request rounding to the same rung gets the same bytes,
	// so it - not the raw request - is what a cache key or a size guard
	// is written against.
	Box int
}

// ArtSourceDTO says where a picture came from: the producer, the
// provider that supplied a fetched one, the URL it was fetched from,
// and which rung of the fallback chain answered.
//
// Zero Source means unattributed, which is what every surface that
// cannot answer the question reports rather than guessing.
type ArtSourceDTO struct {
	Source    string
	Provider  string
	SourceURL string
	Level     string
	// Derived marks a level answering with a member's picture rather
	// than one of its own - an album showing a track's cover, which is
	// the ordinary case for an album nobody gave a durable one. Source
	// is that member's, so this is what keeps a caption from reading as
	// though the album made the choice.
	Derived   bool
	UpdatedAt time.Time
}

// Attributed reports whether this names a producer. An unattributed
// source draws no mark.
func (a ArtSourceDTO) Attributed() bool { return a.Source != "" }

// SyncedLine is one time-synced lyric line.
type SyncedLine struct {
	TimeMS int64
	Text   string
}

// Lyrics is an item's lyrics.
type Lyrics struct {
	PID      string
	Source   string
	Provider string
	Synced   []SyncedLine
	Unsynced string
}

// PlayState is a user's playback state for one item. Rating is nil when
// unrated (an explicit 0 is a valid rating).
type PlayState struct {
	PID        string
	PositionMS int64
	Played     bool
	Finished   bool
	PlayCount  int
	Starred    bool
	Rating     *int
	// LastPlayedAt is when a play was last counted; zero until one has
	// been. A manual played mark leaves it alone, so it reads as the
	// listening record rather than as the flag's age.
	LastPlayedAt time.Time
	UpdatedAt    time.Time
}

// ListenSession is one reported listen, API-shaped.
type ListenSession struct {
	SessionID string
	PID       string
	StartedAt time.Time
	MsPlayed  int64
	SkippedMs int64
	Finished  bool
	Client    string
	Source    string
}

// RejectedListen is one refused session and why.
type RejectedListen struct {
	SessionID string
	Code      string
	Message   string
}

// ListenIngestResult is the outcome of one ingest batch.
type ListenIngestResult struct {
	Accepted   int
	Counted    int // of Accepted, the ones that are listens
	Duplicates int
	Rejected   []RejectedListen
}
