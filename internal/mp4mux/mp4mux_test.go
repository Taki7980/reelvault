package mp4mux

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// frame is one sample of a synthetic track.
type frame struct {
	data []byte
	dur  uint32
	cto  int32
	key  bool
}

// clip describes a single-track fragmented file, the shape Instagram's DASH streams use.
type clip struct {
	handler     string
	id          uint32
	timescale   uint32
	start       uint64 // tfdt of the first fragment
	editDelay   uint32 // empty edit, in the 1000 Hz movie clock
	editMedia   uint32 // media time where playback starts
	perFragment int
	absolute    bool // address samples from the start of the file instead of the moof
	frames      []frame
}

func (c clip) bytes() []byte {
	stsd := full("stsd", 0, 0, slices.Concat(u32(1), boxBytes("zzzz", []byte(c.handler+c.handler))))
	empty := func(kind string, words int) []byte { return full(kind, 0, 0, make([]byte, 4*words)) }
	stbl := boxBytes("stbl", slices.Concat(stsd, empty("stts", 1), empty("stsc", 1), empty("stsz", 2), empty("stco", 1)))
	mdhd := full("mdhd", 0, 0, slices.Concat(make([]byte, 8), u32(c.timescale), u32(0), []byte{0x55, 0xc4, 0, 0}))
	hdlr := full("hdlr", 0, 0, slices.Concat(make([]byte, 4), []byte(c.handler), make([]byte, 13)))
	tkhd := make([]byte, 80)
	binary.BigEndian.PutUint32(tkhd[8:], c.id)
	binary.BigEndian.PutUint32(tkhd[72:], 1080<<16)
	binary.BigEndian.PutUint32(tkhd[76:], 1920<<16)
	var edts []byte
	if c.editDelay > 0 || c.editMedia > 0 {
		var entries []byte
		count := uint32(1)
		if c.editDelay > 0 {
			count = 2
			entries = slices.Concat(u32(c.editDelay), u32(math.MaxUint32), u32(0x10000))
		}
		entries = slices.Concat(entries, u32(0), u32(c.editMedia), u32(0x10000))
		edts = boxBytes("edts", full("elst", 0, 0, slices.Concat(u32(count), entries)))
	}
	trak := boxBytes("trak", slices.Concat(full("tkhd", 0, 3, tkhd), edts,
		boxBytes("mdia", slices.Concat(mdhd, hdlr, boxBytes("minf", stbl)))))
	mvhd := make([]byte, 96)
	binary.BigEndian.PutUint32(mvhd[8:], 1000)
	trex := full("trex", 0, 0, slices.Concat(u32(c.id), u32(1), u32(0), u32(0), u32(0)))
	file := slices.Concat(boxBytes("ftyp", []byte("isom\x00\x00\x00\x00isom")),
		boxBytes("moov", slices.Concat(full("mvhd", 0, 0, mvhd), trak, boxBytes("mvex", trex))))

	per := c.perFragment
	if per == 0 {
		per = len(c.frames)
	}
	clock := c.start
	for group := range slices.Chunk(c.frames, per) {
		build := func(dataOffset uint32) []byte {
			tfhd := full("tfhd", 0, 0x20000, u32(c.id))
			if c.absolute {
				tfhd = full("tfhd", 0, 1, append(u32(c.id), u64(uint64(len(file)))...))
			}
			rows := slices.Concat(u32(uint32(len(group))), u32(dataOffset))
			for _, f := range group {
				flags := uint32(0x10000)
				if f.key {
					flags = 0
				}
				rows = slices.Concat(rows, u32(f.dur), u32(uint32(len(f.data))), u32(flags), u32(uint32(f.cto)))
			}
			return boxBytes("moof", slices.Concat(full("mfhd", 0, 0, u32(1)), boxBytes("traf", slices.Concat(
				tfhd, full("tfdt", 1, 0, u64(clock)), full("trun", 1, 0x1|0x100|0x200|0x400|0x800, rows)))))
		}
		moof := build(0)
		moof = build(uint32(len(moof) + 8))
		var media []byte
		for _, f := range group {
			media = append(media, f.data...)
			clock += uint64(f.dur)
		}
		file = slices.Concat(file, moof, boxBytes("mdat", media))
	}
	return file
}

// makeFrames builds n distinguishable samples with B-frame style reordering for video.
func makeFrames(tag byte, n int, dur uint32, video bool) []frame {
	out := make([]frame, n)
	for i := range out {
		out[i] = frame{data: bytes.Repeat([]byte{tag, byte(i)}, i%5+1), dur: dur, key: !video || i%10 == 0}
		if video {
			out[i].cto = int32([]uint32{2, 4, 1, 1}[i%4] * dur)
		}
	}
	return out
}

func writeClip(t *testing.T, dir, name string, c clip) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, c.bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func open(t *testing.T, path string) *source {
	t.Helper()
	s, err := openSource(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.f.Close() })
	return s
}

func requireFrames(t *testing.T, s *source, got *track, want []frame) {
	t.Helper()
	if len(got.samples) != len(want) {
		t.Fatalf("got %d samples, want %d", len(got.samples), len(want))
	}
	for i, w := range want {
		g := got.samples[i]
		data := make([]byte, g.size)
		if err := readAt(s.f, data, g.off); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, w.data) || g.dur != w.dur || g.cto != w.cto || g.sync != w.key {
			t.Fatalf("sample %d changed: got %v %+v, want %+v", i, data, g, w)
		}
	}
}

func TestMuxKeepsEverySampleAndItsTiming(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		dir := t.TempDir()
		video, audio := makeFrames('v', 95, 512, true), makeFrames('a', 140, 1024, false)
		v := writeClip(t, dir, "v.mp4", clip{handler: "vide", id: 1, timescale: 15360, perFragment: 30, frames: video, absolute: absolute})
		a := writeClip(t, dir, "a.mp4", clip{handler: "soun", id: 1, timescale: 44100, perFragment: 50, frames: audio, absolute: absolute})
		out := filepath.Join(dir, "out.mp4")
		if err := Mux(context.Background(), v, a, out); err != nil {
			t.Fatal(err)
		}
		s := open(t, out)
		if len(s.tracks) != 2 || s.tracks[0].id == s.tracks[1].id {
			t.Fatalf("want two tracks with different ids, got %+v", s.tracks)
		}
		requireFrames(t, s, s.tracks[0], video)
		requireFrames(t, s, s.tracks[1], audio)

		// The result is a plain MP4, so it must survive being read and written again.
		again := filepath.Join(dir, "again.mp4")
		if err := Mux(context.Background(), out, out, again); err != nil {
			t.Fatal(err)
		}
		s = open(t, again)
		requireFrames(t, s, s.tracks[0], video)
		requireFrames(t, s, s.tracks[1], audio)
	}
}

func TestMuxPutsTheIndexBeforeTheMedia(t *testing.T) {
	dir := t.TempDir()
	v := writeClip(t, dir, "v.mp4", clip{handler: "vide", id: 7, timescale: 1000, frames: makeFrames('v', 4, 40, true)})
	out := filepath.Join(dir, "out.mp4")
	if err := Mux(context.Background(), v, "", out); err != nil {
		t.Fatal(err)
	}
	s := open(t, out)
	top, err := boxes(s.f, 0, s.size)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, b := range top {
		order = append(order, b.typ)
	}
	if !slices.Equal(order, []string{"ftyp", "moov", "mdat"}) {
		t.Fatalf("box order %v", order)
	}
	if len(s.tracks) != 1 || !s.tracks[0].video {
		t.Fatalf("want one video track, got %+v", s.tracks)
	}
}

func TestMuxKeepsAudioInSyncWithVideo(t *testing.T) {
	tests := []struct {
		name         string
		video, audio clip
		want         float64 // seconds the audio starts after the video
	}{
		{"both at zero", clip{}, clip{}, 0},
		{"shared late start is dropped", clip{start: 10000}, clip{start: 480000}, 0},
		{"audio fragment starts later", clip{}, clip{start: 24000}, 0.5},
		{"audio priming is hidden", clip{}, clip{editMedia: 1024}, -1024.0 / 48000},
		{"video reorder delay is hidden", clip{editMedia: 80}, clip{}, 0.08},
		{"empty edit delays audio", clip{}, clip{editDelay: 250}, 0.25},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.video.handler, tt.video.id, tt.video.timescale, tt.video.frames = "vide", 1, 1000, makeFrames('v', 50, 40, true)
			tt.audio.handler, tt.audio.id, tt.audio.timescale, tt.audio.frames = "soun", 1, 48000, makeFrames('a', 90, 1024, false)
			v, a := writeClip(t, dir, "v.mp4", tt.video), writeClip(t, dir, "a.mp4", tt.audio)
			out := filepath.Join(dir, "out.mp4")
			if err := Mux(context.Background(), v, a, out); err != nil {
				t.Fatal(err)
			}
			s := open(t, out)
			got := s.tracks[1].startOffset() - s.tracks[0].startOffset()
			if math.Abs(got-tt.want) > 0.0001 {
				t.Fatalf("audio starts %.5fs after video, want %.5fs", got, tt.want)
			}
		})
	}
}

func TestMuxFailureLeavesNoOutput(t *testing.T) {
	dir := t.TempDir()
	good := clip{handler: "vide", id: 1, timescale: 1000, frames: makeFrames('v', 20, 40, true)}
	video := writeClip(t, dir, "v.mp4", good)
	cut := filepath.Join(dir, "cut.mp4")
	if err := os.WriteFile(cut, good.bytes()[:len(good.bytes())-9], 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.mp4")
	if err := os.WriteFile(bad, []byte{0, 0, 0, 40, 'm', 'o', 'o', 'v'}, 0o600); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name         string
		ctx          context.Context
		video, audio string
		want         error
	}{
		{"cancelled", cancelled, video, "", context.Canceled},
		{"broken video", context.Background(), bad, "", nil},
		{"download cut short", context.Background(), cut, "", nil},
		{"audio file has no audio", context.Background(), video, video, nil},
		{"missing file", context.Background(), filepath.Join(dir, "none.mp4"), "", os.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out.mp4")
			err := Mux(tt.ctx, tt.video, tt.audio, out)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("got error %v, want %v", err, tt.want)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("output remains: %v", err)
			}
		})
	}
}

// FuzzMux checks that damaged downloads are rejected without a crash.
func FuzzMux(f *testing.F) {
	f.Add(clip{handler: "vide", id: 1, timescale: 1000, editDelay: 5, perFragment: 2, frames: makeFrames('v', 5, 40, true)}.bytes())
	f.Add([]byte{0, 0, 0, 0, 'm', 'd', 'a', 't'})
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		in := filepath.Join(dir, "in.mp4")
		if err := os.WriteFile(in, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = Mux(context.Background(), in, "", filepath.Join(dir, "out.mp4"))
	})
}
