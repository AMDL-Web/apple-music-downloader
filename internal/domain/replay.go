package domain

// ReplayIndex is the response of GET /api/v1/replay/index: the user's
// available Replay years and All-Time summary.
type ReplayIndex struct {
	AccountID       string            `json:"account_id"`
	Storefront      string            `json:"storefront,omitempty"`
	Items           []ReplayIndexItem `json:"items"`
	Years           []int             `json:"years"`
	HasAllTime      bool              `json:"has_all_time"`
	FirstYear       int               `json:"first_year,omitempty"`
	DefaultPeriodID string            `json:"default_period_id,omitempty"`
	LatestYear      int               `json:"latest_year,omitempty"`
	IsEndOfYear     bool              `json:"is_end_of_year"`
}

// ReplayIndexItem represents one selectable Replay period returned by index.
type ReplayIndexItem struct {
	ID      string `json:"id"`
	Period  string `json:"period"`
	Year    int    `json:"year,omitempty"`
	Name    string `json:"name,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// ReplayMonthIndex is the response of GET /api/v1/replay/years/{year}/months.
type ReplayMonthIndex struct {
	AccountID    string               `json:"account_id"`
	Storefront   string               `json:"storefront,omitempty"`
	Year         int                  `json:"year"`
	LatestYear   int                  `json:"latest_year,omitempty"`
	IsEndOfYear  bool                 `json:"is_end_of_year"`
	DefaultMonth int                  `json:"default_month,omitempty"`
	Months       []ReplayMonthSummary `json:"months"`
}

// ReplayMonthSummary describes one month slot in a Replay year.
type ReplayMonthSummary struct {
	ID                  string `json:"id"`
	Year                int    `json:"year"`
	Month               int    `json:"month"`
	Name                string `json:"name,omitempty"`
	Description         string `json:"description,omitempty"`
	ListenTimeInMinutes int    `json:"listen_time_in_minutes"`
	UniqueSongCount     int    `json:"unique_song_count"`
	UniqueArtistCount   int    `json:"unique_artist_count"`
	UniqueAlbumCount    int    `json:"unique_album_count"`
	UniqueGenreCount    int    `json:"unique_genre_count"`
	UniquePlaylistCount int    `json:"unique_playlist_count"`
	UniqueStationCount  int    `json:"unique_station_count"`
	TopSongCount        int    `json:"top_song_count"`
}

// ReplayMonthsAbridged is the response of GET /api/v1/replay/years/{year}/abridged.
type ReplayMonthsAbridged struct {
	AccountID  string                `json:"account_id"`
	Storefront string                `json:"storefront,omitempty"`
	Year       int                   `json:"year"`
	Months     []ReplayMonthAbridged `json:"months"`
}

// ReplayMonthAbridged holds the abridged monthly breakdown for Highlight Reel.
type ReplayMonthAbridged struct {
	ID                  string           `json:"id"`
	Year                int              `json:"year"`
	Month               int              `json:"month"`
	Name                string           `json:"name,omitempty"`
	Description         string           `json:"description,omitempty"`
	ListenTimeInMinutes int              `json:"listen_time_in_minutes"`
	UniqueArtistCount   int              `json:"unique_artist_count"`
	TopSongs            []ReplayMediaRef `json:"top_songs"`
	TopArtists          []ReplayMediaRef `json:"top_artists"`
	TopAlbums           []ReplayMediaRef `json:"top_albums"`
}

// ReplayPeriod is the response of GET /api/v1/replay/periods/{period_id}:
// merged Page+Highlights for year-YYYY, monthly summary for month-YYYY-M, or
// All-Time summary for all-time.
type ReplayPeriod struct {
	AccountID                       string                   `json:"account_id"`
	Storefront                      string                   `json:"storefront,omitempty"`
	ID                              string                   `json:"id"`
	Period                          string                   `json:"period"`
	Name                            string                   `json:"name,omitempty"`
	Description                     string                   `json:"description,omitempty"`
	Year                            int                      `json:"year,omitempty"`
	Month                           int                      `json:"month,omitempty"`
	ListenTimeInMinutes             int                      `json:"listen_time_in_minutes"`
	PreviousYearListenTimeInMinutes int                      `json:"previous_year_listen_time_in_minutes,omitempty"`
	DailyAverageListenTimeInMinutes int                      `json:"daily_average_listen_time_in_minutes,omitempty"`
	UniqueSongCount                 int                      `json:"unique_song_count"`
	UniqueArtistCount               int                      `json:"unique_artist_count"`
	UniqueAlbumCount                int                      `json:"unique_album_count"`
	UniqueGenreCount                int                      `json:"unique_genre_count"`
	UniquePlaylistCount             int                      `json:"unique_playlist_count"`
	UniqueStationCount              int                      `json:"unique_station_count"`
	TopSongCount                    int                      `json:"top_song_count"`
	AchievedMilestoneCount          int                      `json:"achieved_milestone_count"`
	ListeningStreaks                []ReplayStreak           `json:"listening_streaks,omitempty"`
	EditorialTags                   []ReplayEditorialTag     `json:"editorial_tags,omitempty"`
	ViewOrder                       []string                 `json:"view_order,omitempty"`
	HighlightReel                   *ReplayHighlightReelMeta `json:"highlight_reel,omitempty"`
	Playlist                        *ReplayPlaylistRef       `json:"playlist,omitempty"`
	TopSongs                        *ReplayView              `json:"top_songs,omitempty"`
	TopArtists                      *ReplayView              `json:"top_artists,omitempty"`
	TopAlbums                       *ReplayView              `json:"top_albums,omitempty"`
	TopGenres                       *ReplayView              `json:"top_genres,omitempty"`
	TopPlaylists                    *ReplayView              `json:"top_playlists,omitempty"`
	TopStations                     *ReplayView              `json:"top_stations,omitempty"`
	TopArtistByMonth                *ReplayView              `json:"top_artist_by_month,omitempty"`
	TopSongByMonth                  *ReplayView              `json:"top_song_by_month,omitempty"`
	TopAlbumByMonth                 *ReplayView              `json:"top_album_by_month,omitempty"`
	Milestones                      *ReplayView              `json:"milestones,omitempty"`
	YearComparison                  *ReplayYearComparison    `json:"year_comparison,omitempty"`
	HighestMilestones               []ReplayMilestone        `json:"highest_milestones,omitempty"`
	AllTimeTopArtists               []ReplayEntry            `json:"all_time_top_artists,omitempty"`
	HighlightsPartial               bool                     `json:"highlights_partial,omitempty"`
}

// ReplayStreak holds one listening streak interval.
type ReplayStreak struct {
	LengthInDays int    `json:"length_in_days"`
	StartDate    string `json:"start_date,omitempty"`
	EndDate      string `json:"end_date,omitempty"`
}

// ReplayEditorialTag holds one mood, activity, or decade tag and its frequency.
type ReplayEditorialTag struct {
	Tag       string  `json:"tag"`
	Frequency float64 `json:"frequency"`
}

// ReplayArtwork describes one editorial artwork image flavor.
type ReplayArtwork struct {
	URL    string         `json:"url,omitempty"`
	Width  int            `json:"width,omitempty"`
	Height int            `json:"height,omitempty"`
	Colors *ArtworkColors `json:"colors,omitempty"`
}

// ReplayHighlightReelMeta describes the Highlight Reel CTA metadata on a year.
type ReplayHighlightReelMeta struct {
	Title          string         `json:"title,omitempty"`
	CTATitle       string         `json:"cta_title,omitempty"`
	URL            string         `json:"url,omitempty"`
	DesktopArtwork *ReplayArtwork `json:"desktop_artwork,omitempty"`
	MobileArtwork  *ReplayArtwork `json:"mobile_artwork,omitempty"`
}

// ReplayPlaylistRef describes the personalized Replay playlist (pl.rp-*)
// linked to a summary.
type ReplayPlaylistRef struct {
	ID               string         `json:"id"`
	Name             string         `json:"name,omitempty"`
	Title            string         `json:"title,omitempty"`
	ArtistNames      string         `json:"artist_names,omitempty"`
	PlaylistType     string         `json:"playlist_type,omitempty"`
	URL              string         `json:"url,omitempty"`
	ArtworkURL       string         `json:"artwork_url,omitempty"`
	ArtworkColors    *ArtworkColors `json:"artwork_colors,omitempty"`
	SuperHeroWideURL string         `json:"super_hero_wide_url,omitempty"`
	SuperHeroTallURL string         `json:"super_hero_tall_url,omitempty"`
	SquareVideoURL   string         `json:"square_video_url,omitempty"`
	WideVideoURL     string         `json:"wide_video_url,omitempty"`
	TallVideoURL     string         `json:"tall_video_url,omitempty"`
	VideoPreviewURL  string         `json:"video_preview_url,omitempty"`
	Resource         *ResourceMark  `json:"resource,omitempty"`
}

// ReplayViewHighlight holds a view-level insight tag (discovery, loyalty, throwback).
type ReplayViewHighlight struct {
	Kind        string `json:"kind"`
	CurrentYear int    `json:"current_year,omitempty"`
	PastYear    int    `json:"past_year,omitempty"`
}

// ReplayView is the unified representation of one Replay view section.
type ReplayView struct {
	Name       string                `json:"name"`
	Title      string                `json:"title,omitempty"`
	ShortTitle string                `json:"short_title,omitempty"`
	Subtitle   string                `json:"subtitle,omitempty"`
	Count      int                   `json:"count"`
	Highlights []ReplayViewHighlight `json:"highlights,omitempty"`
	Items      []ReplayEntry         `json:"items,omitempty"`
	Milestones []ReplayMilestone     `json:"milestones,omitempty"`
	Next       string                `json:"next,omitempty"`
	Href       string                `json:"href,omitempty"`
}

// ReplayViewPage is the response of GET /api/v1/replay/periods/{period_id}/views/{view}.
type ReplayViewPage struct {
	AccountID  string `json:"account_id"`
	Storefront string `json:"storefront,omitempty"`
	PeriodID   string `json:"period_id"`
	ReplayView
}

// ReplayInsightHistory records multi-year listener tier achievements on an artist.
type ReplayInsightHistory struct {
	Kind            string `json:"kind"`
	AchievedYears   []int  `json:"achieved_years,omitempty"`
	OccurrenceCount int    `json:"occurrence_count"`
}

// ReplayMediaRef describes a catalog song, artist, album, playlist, station,
// or genre referenced by Replay.
type ReplayMediaRef struct {
	ID                 string         `json:"id,omitempty"`
	Type               string         `json:"type,omitempty"`
	Name               string         `json:"name,omitempty"`
	ArtistName         string         `json:"artist_name,omitempty"`
	AlbumName          string         `json:"album_name,omitempty"`
	URL                string         `json:"url,omitempty"`
	ArtworkURL         string         `json:"artwork_url,omitempty"`
	FallbackArtworkURL string         `json:"fallback_artwork_url,omitempty"`
	PreviewURL         string         `json:"preview_url,omitempty"`
	ContentRating      string         `json:"content_rating,omitempty"`
	SquareVideoURL     string         `json:"square_video_url,omitempty"`
	WideVideoURL       string         `json:"wide_video_url,omitempty"`
	TallVideoURL       string         `json:"tall_video_url,omitempty"`
	VideoPreviewURL    string         `json:"video_preview_url,omitempty"`
	ArtworkColors      *ArtworkColors `json:"artwork_colors,omitempty"`
	GenreNames         []string       `json:"genre_names,omitempty"`
	InFavorites        bool           `json:"in_favorites,omitempty"`
	Unavailable        bool           `json:"unavailable,omitempty"`
	Resource           *ResourceMark  `json:"resource,omitempty"`
}

// ReplayEntry is one ranked or monthly-winner row inside a ReplayView.
type ReplayEntry struct {
	SummaryID           string                 `json:"summary_id,omitempty"`
	Rank                int                    `json:"rank"`
	Year                int                    `json:"year,omitempty"`
	ListenTimeInMinutes int                    `json:"listen_time_in_minutes,omitempty"`
	PlayCount           int                    `json:"play_count,omitempty"`
	PeakMonth           int                    `json:"peak_month,omitempty"`
	FirstListenYear     int                    `json:"first_listen_year,omitempty"`
	FirstPlayed         string                 `json:"first_played,omitempty"`
	LastPlayed          string                 `json:"last_played,omitempty"`
	Months              []int                  `json:"months,omitempty"`
	GenreID             string                 `json:"genre_id,omitempty"`
	GenreName           string                 `json:"genre_name,omitempty"`
	ParentID            string                 `json:"parent_id,omitempty"`
	ParentName          string                 `json:"parent_name,omitempty"`
	ArtistNames         string                 `json:"artist_names,omitempty"`
	PlaylistType        string                 `json:"playlist_type,omitempty"`
	InsightKinds        []string               `json:"insight_kinds,omitempty"`
	InsightHistory      []ReplayInsightHistory `json:"insight_history,omitempty"`
	Item                ReplayMediaRef         `json:"item"`
	TopSong             *ReplayMediaRef        `json:"top_song,omitempty"`
	TrackPreviews       []ReplayMediaRef       `json:"track_previews,omitempty"`
}

// ReplayYearComparison holds year-over-year comparison cards on a yearly summary.
type ReplayYearComparison struct {
	Title     string                 `json:"title,omitempty"`
	Year      int                    `json:"year,omitempty"`
	PriorYear int                    `json:"prior_year,omitempty"`
	Cards     []ReplayComparisonCard `json:"cards"`
}

// ReplayComparisonCard compares the current and prior year top item for one category.
type ReplayComparisonCard struct {
	Type    string       `json:"type"`
	Title   string       `json:"title,omitempty"`
	Current *ReplayEntry `json:"current,omitempty"`
	Prior   *ReplayEntry `json:"prior,omitempty"`
}

// ReplayMilestone describes an achieved or in-progress Replay milestone.
type ReplayMilestone struct {
	ID                  string `json:"id"`
	Href                string `json:"href,omitempty"`
	Kind                string `json:"kind,omitempty"`
	Status              string `json:"status,omitempty"`
	Name                string `json:"name,omitempty"`
	Value               string `json:"value,omitempty"`
	DateReached         string `json:"date_reached,omitempty"`
	ArtworkDarkURL      string `json:"artwork_dark_url,omitempty"`
	ArtworkLightURL     string `json:"artwork_light_url,omitempty"`
	ListenTimeInMinutes int    `json:"listen_time_in_minutes,omitempty"`
}

// ReplayMilestoneSnapshot pairs a milestone with its historical top artists,
// songs, and albums at attainment time.
type ReplayMilestoneSnapshot struct {
	ReplayMilestone
	TopArtists []ReplayMediaRef `json:"top_artists"`
	TopSongs   []ReplayMediaRef `json:"top_songs"`
	TopAlbums  []ReplayMediaRef `json:"top_albums"`
}

// ReplayMilestones is the response of GET /api/v1/replay/years/{year}/milestones.
type ReplayMilestones struct {
	AccountID  string                    `json:"account_id"`
	Storefront string                    `json:"storefront,omitempty"`
	Year       int                       `json:"year"`
	Milestones []ReplayMilestoneSnapshot `json:"milestones"`
}

// ReplayShareAsset is the response of GET /api/v1/replay/periods/{period_id}/share-asset.
type ReplayShareAsset struct {
	AccountID   string `json:"account_id"`
	Storefront  string `json:"storefront,omitempty"`
	PeriodID    string `json:"period_id"`
	TemplateURL string `json:"template_url"`
	URL         string `json:"url"`
	Format      string `json:"format"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
}
