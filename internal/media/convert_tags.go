package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/image/draw"

	"amdl/internal/applemusic"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// convertedCoverPx bounds the artwork of a converted copy. Classic iPods and
// iTunes decode it at a few hundred pixels, and a full-size cover can outweigh
// the audio of a 128 kbps track.
const convertedCoverPx = 600

var lyricTimestamp = regexp.MustCompile(`[\[<]\d{1,3}:\d{2}(?:[.:]\d{1,3})?[\]>]`)

// CopyTagsToConverted copies the standard tags and the front cover src already
// has onto dst, a freshly encoded .m4a, .mp3, .flac, .aiff or .wav file. It invents nothing:
// a field src lacks stays absent. Apple's store identifiers and freeform atoms
// describe the original file, so a converted copy does not carry them.
func CopyTagsToConverted(ctx context.Context, src, dst string) error {
	from, err := readConvertTags(src)
	if err != nil {
		return fmt.Errorf("read tags: %w", err)
	}
	cover := convertedCover(from.Pictures)
	switch strings.ToLower(filepath.Ext(dst)) {
	case ".m4a":
		tags := ammp4.TrackTags{
			Title: from.Title, Artist: from.Artist, Album: from.Album, AlbumArtist: from.AlbumArtist,
			Composer: from.Composer, Genre: from.Genre, Lyrics: plainLyrics(from.Lyrics),
			TrackNumber: from.TrackNumber, TrackTotal: from.TrackTotal,
			DiscNumber: from.DiscNumber, DiscTotal: from.DiscTotal,
			Date: from.Date, Copyright: from.Copyright,
			TitleSort: from.TitleSort, ArtistSort: from.ArtistSort, AlbumSort: from.AlbumSort,
			AlbumArtistSort: from.AlbumArtistSort, ComposerSort: from.ComposerSort,
			Advisory: from.Advisory, Compilation: from.Compilation,
		}
		if len(cover) > 0 {
			tags.Pictures = []ammp4.TrackPicture{{Format: ammp4.ImageJPEG, Data: cover}}
		}
		return ammp4.WriteTags(ctx, dst, tags, ammp4.TagWriteOptions{})
	case ".mp3":
		return writeMP3Tags(ctx, dst, convertSong(from), cover, nil)
	case ".flac":
		return writeConvertedFLACTags(ctx, dst, convertFLACTags(from), cover)
	case ".aiff", ".wav":
		return appendID3Chunk(dst, encodeID3v23Tag(convertSong(from), cover, nil))
	}
	return fmt.Errorf("no tag writer for %s", filepath.Ext(dst))
}

func convertSong(t ammp4.TrackTags) applemusic.Song {
	song := applemusic.Song{
		Name: t.Title, ArtistName: t.Artist, AlbumName: t.Album, AlbumArtist: t.AlbumArtist,
		ComposerName: t.Composer, Copyright: t.Copyright, RecordLabel: t.Publisher, ReleaseDate: t.Date,
		TrackNumber: t.TrackNumber, TrackCount: t.TrackTotal, DiscNumber: t.DiscNumber, DiscCount: t.DiscTotal,
	}
	if t.Genre != "" {
		song.GenreNames = []string{t.Genre}
	}
	return song
}

func readConvertTags(path string) (ammp4.TrackTags, error) {
	f, err := os.Open(path)
	if err != nil {
		return ammp4.TrackTags{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return ammp4.TrackTags{}, err
	}
	if !isFLACFilePath(path) {
		return ammp4.ReadTags(f, stat.Size())
	}
	blocks, _, err := readFLACMetadataBlocks(f, stat.Size())
	if err != nil {
		return ammp4.TrackTags{}, err
	}
	var t ammp4.TrackTags
	for _, b := range blocks {
		if b.typ != flacBlockVorbisComment && b.typ != flacBlockPicture {
			continue
		}
		payload := make([]byte, b.payloadLen)
		if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), payload); err != nil {
			return ammp4.TrackTags{}, err
		}
		if b.typ == flacBlockPicture {
			if data := flacPictureData(payload); len(data) > 0 && len(t.Pictures) == 0 {
				t.Pictures = []ammp4.TrackPicture{{Data: data}}
			}
			continue
		}
		_, comments, err := parseVorbisCommentPayload(payload)
		if err != nil {
			return ammp4.TrackTags{}, err
		}
		for _, c := range comments {
			setConvertTag(&t, strings.ToUpper(c.Key), c.Value)
		}
	}
	return t, nil
}

func setConvertTag(t *ammp4.TrackTags, key, value string) {
	text := map[string]*string{
		"TITLE": &t.Title, "ARTIST": &t.Artist, "ALBUM": &t.Album, "ALBUMARTIST": &t.AlbumArtist,
		"COMPOSER": &t.Composer, "GENRE": &t.Genre, "DATE": &t.Date, "COPYRIGHT": &t.Copyright,
		"PUBLISHER": &t.Publisher, "LYRICS": &t.Lyrics, "TITLESORT": &t.TitleSort, "ARTISTSORT": &t.ArtistSort,
		"ALBUMSORT": &t.AlbumSort, "ALBUMARTISTSORT": &t.AlbumArtistSort, "COMPOSERSORT": &t.ComposerSort,
	}
	if p := text[key]; p != nil {
		if *p == "" {
			*p = value
		}
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n <= 0 {
		return
	}
	switch key {
	case "TRACKNUMBER":
		t.TrackNumber = n
	case "TRACKTOTAL":
		t.TrackTotal = n
	case "DISCNUMBER":
		t.DiscNumber = n
	case "DISCTOTAL":
		t.DiscTotal = n
	case "COMPILATION":
		t.Compilation = n == 1
	case "ITUNESADVISORY":
		switch n {
		case 1:
			t.Advisory = ammp4.AdvisoryExplicit
		case 2:
			t.Advisory = ammp4.AdvisoryClean
		}
	}
}

// flacPictureData returns the image bytes of a PICTURE block (RFC 9639 8.8),
// or nil when its lengths do not fit the block.
func flacPictureData(b []byte) []byte {
	// Each step skips a fixed run and then reads a length-prefixed field.
	field := func(skip int) []byte {
		if len(b) < skip+4 {
			b = nil
			return nil
		}
		n := uint64(binary.BigEndian.Uint32(b[skip:]))
		b = b[skip+4:]
		if n > uint64(len(b)) {
			b = nil
			return nil
		}
		out := b[:n]
		b = b[n:]
		return out
	}
	field(4)         // picture type, then MIME type
	field(0)         // description
	return field(16) // width, height, depth and color count, then the image
}

// convertedCover re-encodes the first picture as a baseline JPEG no larger than
// convertedCoverPx. An image that cannot be decoded is left out: the song is
// still worth converting without it.
func convertedCover(pictures []ammp4.TrackPicture) []byte {
	if len(pictures) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(pictures[0].Data))
	if err != nil || img.Bounds().Empty() {
		return nil
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if longest := max(w, h); longest > convertedCoverPx {
		w, h = max(1, w*convertedCoverPx/longest), max(1, h*convertedCoverPx/longest)
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(out, out.Bounds(), img, img.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 88}); err != nil {
		return nil
	}
	return buf.Bytes()
}

// plainLyrics drops LRC timestamps, which a player without synced lyrics would
// print, and TTML documents, which it cannot show at all.
func plainLyrics(s string) string {
	if strings.HasPrefix(strings.TrimSpace(s), "<") && strings.Contains(s, "<tt") {
		return ""
	}
	lines := strings.Split(lyricTimestamp.ReplaceAllString(s, ""), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// convertFLACTags is the inverse of setConvertTag.
func convertFLACTags(t ammp4.TrackTags) []flacTag {
	var out []flacTag
	add := func(key, value string) {
		if value != "" {
			out = append(out, flacTag{Key: key, Value: value})
		}
	}
	num := func(key string, n int) {
		if n > 0 {
			add(key, strconv.Itoa(n))
		}
	}
	add("TITLE", t.Title)
	add("ARTIST", t.Artist)
	add("ALBUM", t.Album)
	add("ALBUMARTIST", t.AlbumArtist)
	add("COMPOSER", t.Composer)
	add("GENRE", t.Genre)
	add("DATE", t.Date)
	add("COPYRIGHT", t.Copyright)
	add("PUBLISHER", t.Publisher)
	num("TRACKNUMBER", t.TrackNumber)
	num("TRACKTOTAL", t.TrackTotal)
	num("DISCNUMBER", t.DiscNumber)
	num("DISCTOTAL", t.DiscTotal)
	add("TITLESORT", t.TitleSort)
	add("ARTISTSORT", t.ArtistSort)
	add("ALBUMSORT", t.AlbumSort)
	add("ALBUMARTISTSORT", t.AlbumArtistSort)
	add("COMPOSERSORT", t.ComposerSort)
	if t.Compilation {
		add("COMPILATION", "1")
	}
	switch t.Advisory {
	case ammp4.AdvisoryExplicit:
		add("ITUNESADVISORY", "1")
	case ammp4.AdvisoryClean:
		add("ITUNESADVISORY", "2")
	}
	add("LYRICS", plainLyrics(t.Lyrics))
	return out
}

// writeConvertedFLACTags rewrites the freshly encoded path with tags and cover
// in place of the encoder's own comments, pictures and padding. The audio
// frames and the blocks that describe them are copied unchanged.
func writeConvertedFLACTags(ctx context.Context, path string, tags []flacTag, cover []byte) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	blocks, audio, err := readFLACMetadataBlocks(in, st.Size())
	if err != nil {
		return err
	}
	var head bytes.Buffer
	head.WriteString("fLaC")
	for _, b := range blocks {
		if b.typ == flacBlockVorbisComment || b.typ == flacBlockPicture || b.typ == flacBlockPadding {
			continue
		}
		_ = writeFLACBlockHeader(&head, b.typ, false, int(b.payloadLen))
		if _, err := io.Copy(&head, io.NewSectionReader(in, b.payloadOff, b.payloadLen)); err != nil {
			return err
		}
	}
	picture, _, err := encodeFLACPicturePayload(cover)
	if err != nil {
		return err
	}
	if len(picture) > 0 {
		_ = writeFLACBlockHeader(&head, flacBlockPicture, false, len(picture))
		head.Write(picture)
	}
	comments, err := encodeVorbisCommentPayload("", tags)
	if err != nil {
		return err
	}
	_ = writeFLACBlockHeader(&head, flacBlockVorbisComment, true, len(comments))
	head.Write(comments)

	tmp := path + ".tagged"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	defer out.Close()
	if _, err := out.Write(head.Bytes()); err != nil {
		return err
	}
	if _, err := copyWithContext(ctx, out, io.NewSectionReader(in, audio, st.Size()-audio), make([]byte, 256<<10)); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = in.Close() // Windows cannot replace an open file
	return replaceFile(ctx, tmp, path)
}

// appendID3Chunk adds tag as the ID3 chunk of an AIFF or WAV file and grows
// the container's size to match. iTunes reads the AIFF one ("ID3 "); the WAV
// one ("id3 ") is for other players, as iTunes shows no tags for WAV.
func appendID3Chunk(path string, tag []byte) error {
	if len(tag) == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var head [12]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return err
	}
	var order binary.ByteOrder
	var id string
	switch kind := string(head[:4]) + string(head[8:]); kind {
	case "FORMAIFF", "FORMAIFC":
		order, id = binary.BigEndian, "ID3 "
	case "RIFFWAVE":
		order, id = binary.LittleEndian, "id3 "
	default:
		return fmt.Errorf("not an AIFF or WAV file")
	}
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	var chunk bytes.Buffer
	if end%2 != 0 {
		chunk.WriteByte(0)
	}
	chunk.WriteString(id)
	_ = binary.Write(&chunk, order, uint32(len(tag)))
	chunk.Write(tag)
	if len(tag)%2 != 0 {
		chunk.WriteByte(0)
	}
	size := end + int64(chunk.Len()) - 8
	if size > 0xFFFFFFFF {
		return fmt.Errorf("file too large for tags")
	}
	if _, err := f.Write(chunk.Bytes()); err != nil {
		return err
	}
	order.PutUint32(head[4:8], uint32(size))
	if _, err := f.WriteAt(head[4:8], 4); err != nil {
		return err
	}
	return f.Close()
}
