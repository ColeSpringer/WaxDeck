// Package mp3join joins MP3 streams end to end into one stream of bare
// Layer III frames, by copying them. Reading a stream is WaxFlow's: its
// demuxer passes the tags and whatever else is no frame, tells apart files
// joined end to end within one stream, and says which samples are a
// stream's own padding and how far a cut one falls short. What is here is
// the join, which WaxFlow has only as an encode: which frames go out, what
// makes a stream too short to pass for whole, and Response, which serves
// the join as one HTTP response.
//
// A stream's first audio frame references no bit reservoir before it, so
// streams join at frame boundaries.
package mp3join

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/colespringer/waxflow/codec"
	"github.com/colespringer/waxflow/container"
	"github.com/colespringer/waxflow/container/mpa"
	"github.com/colespringer/waxflow/format"
)

// Shape is a stream's sample rate and channel count, which a player sets
// its decoder up for once per stream.
type Shape struct{ Rate, Channels int }

// ErrShape is a stream whose frames are not the shape it was copied as.
var ErrShape = errors.New("mp3join: the stream is not the shape asked for")

// Stream is what Copy found in one stream.
type Stream struct {
	// Frames counts the audio frames read, those left out as padding
	// included, and Samples is what they decode to, at Rate.
	Frames  int
	Samples int64
	Rate    int
	// Stated says the stream states its own length, and Missing is how many
	// samples of that it did not hold.
	Stated  bool
	Missing int64
}

// Shortfall is how far a stream that ended cleanly fell short of its
// length, zero when it did not. A file cut short on disk reads to a clean
// end, so the length is the only sign. That length is the lesser of what
// the stream itself states and lengthMS, its length as known elsewhere
// (zero when unknown); so a hint either one overstates breaks nothing, and
// the slack, a second or 2% of the length, covers what each one rounds.
func (s Stream) Shortfall(lengthMS int64) float64 {
	read, want := float64(s.Samples)/float64(s.Rate), math.Inf(1)
	if s.Stated {
		want = float64(s.Samples+s.Missing) / float64(s.Rate)
	}
	if lengthMS > 0 {
		want = min(want, float64(lengthMS)/1000)
	}
	if math.IsInf(want, 1) || read >= want-max(1, want/50) {
		return 0
	}
	return want - read
}

// Copy copies the MP3 stream src holds to dst as bare frames. What belongs
// to one stream alone is left out: its tags, the metadata frame stating its
// length, which a player would take for the whole join's, and the last
// frames where they decode to end padding alone. want, when set, is the
// shape the stream must have: another is refused as ErrShape before
// anything is written. flush runs before any read of src, so audio leaves
// as it is read. readErr is the stream breaking (a clean end is nil),
// writeErr dst's.
func Copy(dst io.Writer, src container.Source, want Shape, flush func()) (s Stream, readErr, writeErr error) {
	demux, info, err := format.OpenDemuxer(flushingSource{src, flush}, ".mp3", nil)
	if err != nil {
		return s, err, nil
	}
	t := info.Default()
	if t.Codec != codec.MP3 {
		return s, fmt.Errorf("%w: %s, not MP3", ErrShape, t.Codec), nil
	}
	if got := (Shape{t.Fmt.Rate, t.Fmt.Channels}); want != (Shape{}) && got != want {
		return s, fmt.Errorf("%w: %d Hz x %d, not %d Hz x %d", ErrShape, got.Rate, got.Channels, want.Rate, want.Channels), nil
	}
	s.Rate, s.Stated = t.Fmt.Rate, t.Samples >= 0
	// The packets of a stream that states its length do not carry its end
	// padding. The frames from audioEnd on are held back as that, and go out
	// after all where the stream runs on past them, as one does that opens
	// with a file cut short.
	audioEnd := t.Delay + t.Samples
	var held []byte
	opening := false // behind a metadata frame, ahead of its file's audio
	var pkt container.Packet
	for {
		switch err := demux.ReadPacket(&pkt); {
		case err == io.EOF:
			s.Missing = container.TruncatedOf(demux, t.ID)
			return s, nil, nil
		case err != nil:
			return s, err, nil
		}
		// The first metadata frame is no packet, one of a file joined on
		// behind is.
		if _, _, meta := mpa.MetaFrame(pkt.Data); meta {
			opening = true
			continue
		}
		s.Frames++
		s.Samples += pkt.Dur
		// A frame that plays nothing is a file's end padding, or right behind
		// its metadata frame its encoder's delay, which stays: the frames
		// after it may reach into its bit reservoir.
		silent := pkt.Padding >= pkt.Dur
		opening = opening && silent
		if silent && !opening {
			continue
		}
		if s.Stated && pkt.PTS >= audioEnd && pkt.PTS < audioEnd+t.Padding {
			held = append(held, pkt.Data...)
			continue
		}
		if len(held) > 0 {
			if _, err := dst.Write(held); err != nil {
				return s, nil, err
			}
			held = nil
		}
		if _, err := dst.Write(pkt.Data); err != nil {
			return s, nil, err
		}
	}
}

// flushingSource flushes what was written ahead of every read, which may
// wait on a slow disk.
type flushingSource struct {
	container.Source
	flush func()
}

func (f flushingSource) ReadAt(p []byte, off int64) (int, error) {
	f.flush()
	return f.Source.ReadAt(p, off)
}
