// Package mp4mux joins the first video and audio tracks of MP4 files without
// decoding their samples.
package mp4mux

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
)

type box struct {
	typ              string
	start, data, end int64
}
type sample struct {
	off  int64
	size uint32
	dur  uint32
	cto  int32
	sync bool
}
type track struct {
	id                           uint32
	video                        bool
	timescale                    uint32
	language                     uint16
	tkhd, stsd                   []byte
	trexDur, trexSize, trexFlags uint32
	samples                      []sample

	start      uint64 // decode time of the first sample, in timescale
	movieScale uint32 // clock of editDelay
	editDelay  uint64 // leading empty edit
	editMedia  uint64 // media time where the first real edit begins
}
type source struct {
	f      *os.File
	size   int64
	tracks []*track
}

// Mux losslessly joins the first video track and, when supplied, first audio
// track into a faststart MP4.
func Mux(ctx context.Context, videoPath, audioPath, outPath string) (err error) {
	if ctx == nil {
		return fmt.Errorf("mp4mux: nil context")
	}
	v, err := openSource(videoPath)
	if err != nil {
		return fmt.Errorf("mp4mux: video input: %w", err)
	}
	defer v.f.Close()
	vt := pick(v, true)
	if vt == nil {
		return fmt.Errorf("mp4mux: video input has no video track")
	}
	tracks := []*track{vt}
	srcs := []*source{v}
	if audioPath != "" {
		a, e := openSource(audioPath)
		if e != nil {
			return fmt.Errorf("mp4mux: audio input: %w", e)
		}
		defer a.f.Close()
		at := pick(a, false)
		if at == nil {
			return fmt.Errorf("mp4mux: audio input has no audio track")
		}
		tracks = append(tracks, at)
		srcs = append(srcs, a)
	}
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o666)
	if err != nil {
		return fmt.Errorf("mp4mux: create output: %w", err)
	}
	defer func() {
		if e := out.Close(); e != nil && err == nil {
			err = fmt.Errorf("mp4mux: close output: %w", e)
		}
		if err != nil {
			_ = os.Remove(outPath)
		}
	}()
	return writeOutput(ctx, out, tracks, srcs)
}
func pick(s *source, video bool) *track {
	for _, t := range s.tracks {
		if t.video == video {
			return t
		}
	}
	return nil
}
func readAt(f *os.File, p []byte, off int64) error {
	_, e := f.ReadAt(p, off)
	if e == io.EOF && len(p) > 0 {
		return io.ErrUnexpectedEOF
	}
	return e
}
func boxes(f *os.File, start, end int64) ([]box, error) {
	if start < 0 || end < start {
		return nil, fmt.Errorf("invalid box range")
	}
	var out []box
	for p := start; p < end; {
		if end-p < 8 {
			return nil, fmt.Errorf("truncated box header at %d", p)
		}
		var h [16]byte
		if e := readAt(f, h[:8], p); e != nil {
			return nil, e
		}
		n := int64(binary.BigEndian.Uint32(h[:4]))
		typ := string(h[4:8])
		head := int64(8)
		if n == 1 {
			if end-p < 16 {
				return nil, fmt.Errorf("truncated extended box")
			}
			if e := readAt(f, h[8:16], p+8); e != nil {
				return nil, e
			}
			u := binary.BigEndian.Uint64(h[8:16])
			if u > math.MaxInt64 {
				return nil, fmt.Errorf("box too large")
			}
			n = int64(u)
			head = 16
		} else if n == 0 {
			n = end - p
		}
		if n < head || n > end-p {
			return nil, fmt.Errorf("invalid %s box size %d", typ, n)
		}
		out = append(out, box{typ, p, p + head, p + n})
		p += n
	}
	return out, nil
}
func children(f *os.File, b box) ([]box, error) { return boxes(f, b.data, b.end) }
func find(bs []box, t string) *box {
	for i := range bs {
		if bs[i].typ == t {
			return &bs[i]
		}
	}
	return nil
}
func payload(f *os.File, b box, limit int64) ([]byte, error) {
	n := b.end - b.data
	if n < 0 || n > limit || n > int64(int(^uint(0)>>1)) {
		return nil, fmt.Errorf("oversized %s payload", b.typ)
	}
	p := make([]byte, int(n))
	if e := readAt(f, p, b.data); e != nil {
		return nil, e
	}
	return p, nil
}
func openSource(path string) (*source, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil {
		f.Close()
		return nil, e
	}
	s := &source{f: f, size: st.Size()}
	top, e := boxes(f, 0, s.size)
	if e != nil {
		f.Close()
		return nil, e
	}
	moov := find(top, "moov")
	if moov == nil {
		f.Close()
		return nil, fmt.Errorf("missing moov")
	}
	mb, e := children(f, *moov)
	if e != nil {
		f.Close()
		return nil, e
	}
	var movieScale uint32
	if mvhd := find(mb, "mvhd"); mvhd != nil {
		p, e := payload(f, *mvhd, 1024)
		if e != nil || len(p) < 24 {
			f.Close()
			return nil, fmt.Errorf("invalid mvhd")
		}
		movieScale = binary.BigEndian.Uint32(p[12:16])
		if p[0] == 1 {
			movieScale = binary.BigEndian.Uint32(p[20:24])
		}
	}
	var trex = map[uint32][3]uint32{}
	if mvex := find(mb, "mvex"); mvex != nil {
		cs, _ := children(f, *mvex)
		for _, x := range cs {
			if x.typ == "trex" {
				p, e := payload(f, x, 64)
				if e != nil || len(p) < 24 {
					f.Close()
					return nil, fmt.Errorf("invalid trex")
				}
				trex[binary.BigEndian.Uint32(p[4:8])] = [3]uint32{binary.BigEndian.Uint32(p[12:16]), binary.BigEndian.Uint32(p[16:20]), binary.BigEndian.Uint32(p[20:24])}
			}
		}
	}
	for _, x := range mb {
		if x.typ != "trak" {
			continue
		}
		t, e := parseTrack(f, x, s.size, top, trex)
		if e != nil {
			f.Close()
			return nil, e
		}
		if t != nil {
			t.movieScale = movieScale
			s.tracks = append(s.tracks, t)
		}
	}
	return s, nil
}
func parseTrack(f *os.File, b box, fs int64, top []box, trex map[uint32][3]uint32) (*track, error) {
	cs, e := children(f, b)
	if e != nil {
		return nil, e
	}
	tk := find(cs, "tkhd")
	md := find(cs, "mdia")
	if tk == nil || md == nil {
		return nil, fmt.Errorf("track missing tkhd or mdia")
	}
	t := &track{}
	t.tkhd, e = payload(f, *tk, 1<<20)
	if e != nil {
		return nil, e
	}
	if len(t.tkhd) < 84 {
		return nil, fmt.Errorf("short tkhd")
	}
	ver := t.tkhd[0]
	if ver == 1 {
		if len(t.tkhd) < 96 {
			return nil, fmt.Errorf("short tkhd v1")
		}
		t.id = binary.BigEndian.Uint32(t.tkhd[20:24])
	} else {
		t.id = binary.BigEndian.Uint32(t.tkhd[12:16])
	}
	mc, e := children(f, *md)
	if e != nil {
		return nil, e
	}
	hd := find(mc, "hdlr")
	mi := find(mc, "minf")
	if hd == nil || mi == nil {
		return nil, fmt.Errorf("track missing hdlr or minf")
	}
	hp, e := payload(f, *hd, 1024)
	if e != nil || len(hp) < 12 {
		return nil, fmt.Errorf("invalid hdlr")
	}
	handler := string(hp[8:12])
	t.video = handler == "vide"
	if handler != "vide" && handler != "soun" {
		return nil, nil
	}
	mdhd := find(mc, "mdhd")
	if mdhd == nil {
		return nil, fmt.Errorf("missing mdhd")
	}
	mp, e := payload(f, *mdhd, 1024)
	if e != nil {
		return nil, e
	}
	if len(mp) < 24 {
		return nil, fmt.Errorf("short mdhd")
	}
	if mp[0] == 1 {
		if len(mp) < 34 {
			return nil, fmt.Errorf("short mdhd")
		}
		t.timescale = binary.BigEndian.Uint32(mp[20:24])
		t.language = binary.BigEndian.Uint16(mp[32:34])
	} else {
		t.timescale = binary.BigEndian.Uint32(mp[12:16])
		t.language = binary.BigEndian.Uint16(mp[20:22])
	}
	if t.timescale == 0 {
		return nil, fmt.Errorf("zero timescale")
	}
	if ed := find(cs, "edts"); ed != nil {
		if e = parseEdits(f, *ed, t); e != nil {
			return nil, e
		}
	}
	mic, e := children(f, *mi)
	if e != nil {
		return nil, e
	}
	stbl := find(mic, "stbl")
	if stbl == nil {
		return nil, fmt.Errorf("missing stbl")
	}
	sc, e := children(f, *stbl)
	if e != nil {
		return nil, e
	}
	stsd := find(sc, "stsd")
	if stsd == nil {
		return nil, fmt.Errorf("missing stsd")
	}
	t.stsd, e = payload(f, *stsd, 16<<20)
	if e != nil {
		return nil, e
	}
	if d, ok := trex[t.id]; ok {
		t.trexDur, t.trexSize, t.trexFlags = d[0], d[1], d[2]
	}
	if e = parseProgressive(f, sc, t, top, fs); e != nil {
		return nil, e
	}
	if e = parseFragments(f, top, t, fs); e != nil {
		return nil, e
	}
	return t, nil
}

// parseEdits reads how the source shifts this track on the timeline.
func parseEdits(f *os.File, edts box, t *track) error {
	cs, e := children(f, edts)
	if e != nil {
		return e
	}
	el := find(cs, "elst")
	if el == nil {
		return nil
	}
	p, e := payload(f, *el, 1<<20)
	if e != nil {
		return e
	}
	if len(p) < 8 {
		return fmt.Errorf("short elst")
	}
	n := uint64(binary.BigEndian.Uint32(p[4:8]))
	size := uint64(12)
	if p[0] == 1 {
		size = 20
	}
	if uint64(len(p)) < 8+n*size {
		return fmt.Errorf("short elst entries")
	}
	for i := uint64(0); i < n; i++ {
		q := p[8+i*size:]
		span, media := uint64(binary.BigEndian.Uint32(q)), int64(int32(binary.BigEndian.Uint32(q[4:])))
		if p[0] == 1 {
			span, media = binary.BigEndian.Uint64(q), int64(binary.BigEndian.Uint64(q[8:]))
		}
		if media >= 0 {
			t.editMedia = uint64(media)
			return nil
		}
		t.editDelay += span
	}
	return nil
}

func parseProgressive(f *os.File, cs []box, t *track, top []box, fs int64) error {
	// Fragmented inputs normally have empty progressive tables.
	ss := find(cs, "stsz")
	sc := find(cs, "stsc")
	co := find(cs, "stco")
	if co == nil {
		co = find(cs, "co64")
	}
	ts := find(cs, "stts")
	if ss == nil || sc == nil || co == nil || ts == nil {
		return nil
	}
	p, e := payload(f, *ss, 64<<20)
	if e != nil {
		return e
	}
	if len(p) < 12 {
		return fmt.Errorf("short stsz")
	}
	def := binary.BigEndian.Uint32(p[4:8])
	n := binary.BigEndian.Uint32(p[8:12])
	if uint64(n) > uint64(fs/4+1) {
		return fmt.Errorf("sample count too large")
	}
	sizes := make([]uint32, n)
	if def != 0 {
		for i := range sizes {
			sizes[i] = def
		}
	} else {
		if uint64(len(p)) < 12+uint64(n)*4 {
			return fmt.Errorf("short stsz entries")
		}
		for i := range sizes {
			sizes[i] = binary.BigEndian.Uint32(p[12+i*4:])
		}
	}
	readEntries := func(b box, wide bool) ([]uint64, error) {
		q, e := payload(f, b, 64<<20)
		if e != nil {
			return nil, e
		}
		if len(q) < 8 {
			return nil, fmt.Errorf("short chunk offsets")
		}
		c := binary.BigEndian.Uint32(q[4:8])
		w := 4
		if wide {
			w = 8
		}
		if uint64(len(q)) < 8+uint64(c)*uint64(w) {
			return nil, fmt.Errorf("short offset entries")
		}
		a := make([]uint64, c)
		for i := range a {
			if wide {
				a[i] = binary.BigEndian.Uint64(q[8+i*8:])
			} else {
				a[i] = uint64(binary.BigEndian.Uint32(q[8+i*4:]))
			}
		}
		return a, nil
	}
	offs, e := readEntries(*co, co.typ == "co64")
	if e != nil {
		return e
	}
	q, e := payload(f, *sc, 64<<20)
	if e != nil {
		return e
	}
	if len(q) < 8 {
		return fmt.Errorf("short stsc")
	}
	cn := binary.BigEndian.Uint32(q[4:8])
	if uint64(len(q)) < 8+uint64(cn)*12 {
		return fmt.Errorf("short stsc entries")
	}
	type ent struct{ first, per uint32 }
	runs := make([]ent, cn)
	for i := range runs {
		runs[i] = ent{binary.BigEndian.Uint32(q[8+i*12:]), binary.BigEndian.Uint32(q[12+i*12:])}
	}
	q, e = payload(f, *ts, 64<<20)
	if e != nil {
		return e
	}
	if len(q) < 8 {
		return fmt.Errorf("short stts")
	}
	tn := binary.BigEndian.Uint32(q[4:8])
	if uint64(len(q)) < 8+uint64(tn)*8 {
		return fmt.Errorf("short stts entries")
	}
	durs := make([]uint32, 0, n)
	for i := uint32(0); i < tn; i++ {
		c := binary.BigEndian.Uint32(q[8+i*8:])
		d := binary.BigEndian.Uint32(q[12+i*8:])
		if uint64(len(durs))+uint64(c) > uint64(n) {
			return fmt.Errorf("stts count mismatch")
		}
		for j := uint32(0); j < c; j++ {
			durs = append(durs, d)
		}
	}
	if len(durs) != len(sizes) {
		return fmt.Errorf("stts sample count mismatch")
	}
	var ctts []int32
	if cb := find(cs, "ctts"); cb != nil {
		q, e = payload(f, *cb, 64<<20)
		if e != nil {
			return e
		}
		if len(q) < 8 {
			return fmt.Errorf("short ctts")
		}
		nn := binary.BigEndian.Uint32(q[4:8])
		if uint64(len(q)) < 8+uint64(nn)*8 {
			return fmt.Errorf("short ctts entries")
		}
		for i := uint32(0); i < nn; i++ {
			c := binary.BigEndian.Uint32(q[8+i*8:])
			v := binary.BigEndian.Uint32(q[12+i*8:])
			if uint64(len(ctts))+uint64(c) > uint64(n) {
				return fmt.Errorf("ctts count mismatch")
			}
			for j := uint32(0); j < c; j++ {
				ctts = append(ctts, int32(v))
			}
		}
	}
	var syncs map[uint32]bool
	if sb := find(cs, "stss"); sb != nil {
		q, e = payload(f, *sb, 64<<20)
		if e != nil {
			return e
		}
		if len(q) < 8 {
			return fmt.Errorf("short stss")
		}
		syncs = map[uint32]bool{}
		nn := binary.BigEndian.Uint32(q[4:8])
		if uint64(len(q)) < 8+uint64(nn)*4 {
			return fmt.Errorf("short stss entries")
		}
		for i := uint32(0); i < nn; i++ {
			syncs[binary.BigEndian.Uint32(q[8+i*4:])] = true
		}
	}
	idx := 0
	run := -1
	for ci, off := range offs {
		for run+1 < len(runs) && runs[run+1].first <= uint32(ci+1) {
			run++
		}
		per := uint32(0)
		if run >= 0 {
			per = runs[run].per
		}
		if per == 0 {
			return fmt.Errorf("invalid stsc")
		}
		for j := uint32(0); j < per && idx < len(sizes); j++ {
			ct := int32(0)
			if idx < len(ctts) {
				ct = ctts[idx]
			}
			sy := !t.video || syncs == nil || syncs[uint32(idx+1)]
			s := sample{off: int64(off), size: sizes[idx], dur: durs[idx], cto: ct, sync: sy}
			t.samples = append(t.samples, s)
			off += uint64(sizes[idx])
			idx++
		}
	}
	if idx != len(sizes) {
		return fmt.Errorf("stsc sample count mismatch")
	}
	return nil
}

func parseFragments(f *os.File, top []box, t *track, fs int64) error {
	for _, m := range top {
		if m.typ != "moof" {
			continue
		}
		mc, e := children(f, m)
		if e != nil {
			return e
		}
		for _, tr := range mc {
			if tr.typ != "traf" {
				continue
			}
			tc, e := children(f, tr)
			if e != nil {
				return e
			}
			tf := find(tc, "tfhd")
			if tf == nil {
				continue
			}
			p, e := payload(f, *tf, 128)
			if e != nil || len(p) < 8 {
				return fmt.Errorf("invalid tfhd")
			}
			id := binary.BigEndian.Uint32(p[4:8])
			if id != t.id {
				continue
			}
			flags := uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
			pos := 8
			base := m.start
			if flags&1 != 0 {
				if len(p) < pos+8 {
					return fmt.Errorf("short tfhd base offset")
				}
				base = int64(binary.BigEndian.Uint64(p[pos:]))
				pos += 8
			}
			if flags&2 != 0 {
				pos += 4
			}
			dd, ds, df := t.trexDur, t.trexSize, t.trexFlags
			if flags&8 != 0 {
				if len(p) < pos+4 {
					return fmt.Errorf("short tfhd duration")
				}
				dd = binary.BigEndian.Uint32(p[pos:])
				pos += 4
			}
			if flags&16 != 0 {
				if len(p) < pos+4 {
					return fmt.Errorf("short tfhd size")
				}
				ds = binary.BigEndian.Uint32(p[pos:])
				pos += 4
			}
			if flags&32 != 0 {
				if len(p) < pos+4 {
					return fmt.Errorf("short tfhd flags")
				}
				df = binary.BigEndian.Uint32(p[pos:])
				pos += 4
			}
			decode := uint64(0)
			if tb := find(tc, "tfdt"); tb != nil {
				q, e := payload(f, *tb, 32)
				if e != nil {
					return e
				}
				if len(q) < 8 {
					return fmt.Errorf("short tfdt")
				}
				if q[0] == 1 {
					if len(q) < 12 {
						return fmt.Errorf("short tfdt")
					}
					decode = binary.BigEndian.Uint64(q[4:12])
				} else {
					decode = uint64(binary.BigEndian.Uint32(q[4:8]))
				}
			}
			if len(t.samples) == 0 {
				t.start = decode
			}
			data, placed := base, false
			for _, rb := range tc {
				if rb.typ != "trun" {
					continue
				}
				q, e := payload(f, rb, 64<<20)
				if e != nil {
					return e
				}
				if len(q) < 8 {
					return fmt.Errorf("short trun")
				}
				ver := q[0]
				fl := uint32(q[1])<<16 | uint32(q[2])<<8 | uint32(q[3])
				n := binary.BigEndian.Uint32(q[4:8])
				if uint64(n) > uint64(fs/4+1) {
					return fmt.Errorf("trun count too large")
				}
				i := 8
				if fl&1 != 0 {
					if len(q) < i+4 {
						return fmt.Errorf("short trun offset")
					}
					data = base + int64(int32(binary.BigEndian.Uint32(q[i:])))
					i += 4
				} else if !placed && base == m.start { // media starts right after the moof
					data = m.end
				}
				placed = true
				first := uint32(0)
				if fl&4 != 0 {
					if len(q) < i+4 {
						return fmt.Errorf("short first flags")
					}
					first = binary.BigEndian.Uint32(q[i:])
					i += 4
				}
				for j := uint32(0); j < n; j++ {
					du, sz, sf, cto := dd, ds, df, int32(0)
					if fl&0x100 != 0 {
						if len(q) < i+4 {
							return fmt.Errorf("short trun duration")
						}
						du = binary.BigEndian.Uint32(q[i:])
						i += 4
					}
					if fl&0x200 != 0 {
						if len(q) < i+4 {
							return fmt.Errorf("short trun size")
						}
						sz = binary.BigEndian.Uint32(q[i:])
						i += 4
					}
					if fl&0x400 != 0 {
						if len(q) < i+4 {
							return fmt.Errorf("short trun flags")
						}
						sf = binary.BigEndian.Uint32(q[i:])
						i += 4
					} else if j == 0 && fl&4 != 0 {
						sf = first
					}
					if fl&0x800 != 0 {
						if len(q) < i+4 {
							return fmt.Errorf("short trun cto")
						}
						u := binary.BigEndian.Uint32(q[i:])
						if ver == 1 {
							cto = int32(u)
						} else if u > math.MaxInt32 {
							return fmt.Errorf("composition offset overflow")
						} else {
							cto = int32(u)
						}
						i += 4
					}
					if sz == 0 && fl&0x200 == 0 {
						return fmt.Errorf("missing sample size")
					}
					if data < 0 || int64(sz) > fs-data {
						return fmt.Errorf("sample outside input")
					}
					t.samples = append(t.samples, sample{off: data, size: sz, dur: du, cto: cto, sync: sf&0x10000 == 0})
					data += int64(sz)
				}
			}
		}
	}
	return nil
}

func boxBytes(t string, p []byte) []byte {
	b := make([]byte, 8+len(p))
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	copy(b[4:8], t)
	copy(b[8:], p)
	return b
}

func full(t string, v byte, fl uint32, p []byte) []byte {
	return boxBytes(t, slices.Concat([]byte{v, byte(fl >> 16), byte(fl >> 8), byte(fl)}, p))
}

func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func u64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// movieTimescale is the clock of mvhd, tkhd and the edit lists in the output.
const movieTimescale = 90000

// chunkSeconds is how much of one track is written before switching to the other.
const chunkSeconds = 0.5

// chunk is a run of samples of one track stored back to back.
type chunk struct {
	track, first, count int
	offset              uint64
}

// edit describes where a track sits on the output timeline.
type edit struct {
	delay     uint64 // empty time before the track starts, in movieTimescale
	mediaTime uint64 // leading media to hide (encoder priming), in track timescale
}

func (t *track) mediaDuration() uint64 {
	var d uint64
	for _, s := range t.samples {
		d += uint64(s.dur)
	}
	return d
}

// startOffset is when the first sample is shown, in seconds. It is negative when the
// source hides leading media (AAC priming, B-frame reordering).
func (t *track) startOffset() float64 {
	off := (float64(t.start) - float64(t.editMedia)) / float64(t.timescale)
	if t.movieScale > 0 {
		off += float64(t.editDelay) / float64(t.movieScale)
	}
	return off
}

// planEdits keeps the tracks in sync: a shared lead-in is dropped, a difference is kept.
func planEdits(ts []*track) []edit {
	shared := math.Inf(1)
	for _, t := range ts {
		shared = math.Min(shared, t.startOffset())
	}
	shared = math.Max(shared, 0)
	out := make([]edit, len(ts))
	for i, t := range ts {
		off := t.startOffset() - shared
		if off >= 0 {
			out[i].delay = uint64(math.Round(off * movieTimescale))
			continue
		}
		out[i].mediaTime = min(uint64(math.Round(-off*float64(t.timescale))), t.mediaDuration())
	}
	return out
}

// shownDuration is the visible length of a track in movieTimescale, rounded up so the
// final sample is never cut.
func (t *track) shownDuration(e edit) uint64 {
	d := t.mediaDuration() - e.mediaTime
	scale := uint64(t.timescale)
	return d/scale*movieTimescale + (d%scale*movieTimescale+scale-1)/scale
}

func clamp32(v uint64) uint32 { return uint32(min(v, math.MaxUint32)) }

func makeEdts(t *track, e edit) []byte {
	if e.delay == 0 && e.mediaTime == 0 {
		return nil
	}
	var entries []byte
	count := uint32(1)
	if e.delay > 0 {
		count++
		entries = slices.Concat(entries, u64(e.delay), u64(math.MaxUint64), u32(0x10000))
	}
	entries = slices.Concat(entries, u64(t.shownDuration(e)), u64(e.mediaTime), u32(0x10000))
	return boxBytes("edts", full("elst", 1, 0, slices.Concat(u32(count), entries)))
}

// runs packs equal neighbouring values as (count, value) pairs.
func runs(n int, value func(i int) uint32) []byte {
	var out []byte
	count := uint32(0)
	for i := 0; i < n; {
		j := i + 1
		for j < n && value(j) == value(i) {
			j++
		}
		out = binary.BigEndian.AppendUint32(out, uint32(j-i))
		out = binary.BigEndian.AppendUint32(out, value(i))
		count++
		i = j
	}
	return append(u32(count), out...)
}

func makeTable(t *track, chunks []chunk) []byte {
	n := len(t.samples)
	stts := full("stts", 0, 0, runs(n, func(i int) uint32 { return t.samples[i].dur }))

	var ctts []byte
	hasOffset, negative := false, byte(0)
	for _, s := range t.samples {
		hasOffset = hasOffset || s.cto != 0
		if s.cto < 0 {
			negative = 1
		}
	}
	if hasOffset {
		ctts = full("ctts", negative, 0, runs(n, func(i int) uint32 { return uint32(t.samples[i].cto) }))
	}

	sizes := slices.Concat(u32(0), u32(uint32(n)))
	var sync []byte
	for i, s := range t.samples {
		sizes = binary.BigEndian.AppendUint32(sizes, s.size)
		if s.sync {
			sync = binary.BigEndian.AppendUint32(sync, uint32(i+1))
		}
	}
	var stss []byte
	if t.video && len(sync)/4 < n {
		stss = full("stss", 0, 0, append(u32(uint32(len(sync)/4)), sync...))
	}

	var perChunk, offsets []byte
	entries, last := uint32(0), -1
	for i, c := range chunks {
		if c.count != last {
			perChunk = slices.Concat(perChunk, u32(uint32(i+1)), u32(uint32(c.count)), u32(1))
			entries, last = entries+1, c.count
		}
		offsets = binary.BigEndian.AppendUint64(offsets, c.offset)
	}
	return boxBytes("stbl", slices.Concat(
		boxBytes("stsd", t.stsd), stts, ctts, stss,
		full("stsc", 0, 0, append(u32(entries), perChunk...)),
		full("stsz", 0, 0, sizes),
		full("co64", 0, 0, append(u32(uint32(len(chunks))), offsets...)),
	))
}

// makeTkhd keeps the source size, rotation and volume and sets the id and duration.
func makeTkhd(t *track, id uint32, duration uint64) []byte {
	tail := t.tkhd[24:]
	if t.tkhd[0] == 1 {
		tail = t.tkhd[36:]
	}
	flags := uint32(t.tkhd[1])<<16 | uint32(t.tkhd[2])<<8 | uint32(t.tkhd[3]) | 3 // enabled, in movie
	return full("tkhd", 0, flags, slices.Concat(make([]byte, 8), u32(id), u32(0), u32(clamp32(duration)), tail))
}

func makeMoov(ts []*track, chunks []chunk) []byte {
	edits := planEdits(ts)
	var longest uint64
	var traks []byte
	for i, t := range ts {
		duration := edits[i].delay + t.shownDuration(edits[i])
		longest = max(longest, duration)

		handler, header := "soun", full("smhd", 0, 0, make([]byte, 4))
		if t.video {
			handler, header = "vide", full("vmhd", 0, 1, make([]byte, 8))
		}
		var own []chunk
		for _, c := range chunks {
			if c.track == i {
				own = append(own, c)
			}
		}
		media := t.mediaDuration()
		mdhd := full("mdhd", 1, 0, slices.Concat(make([]byte, 16), u32(t.timescale), u64(media),
			binary.BigEndian.AppendUint16(nil, t.language), make([]byte, 2)))
		hdlr := full("hdlr", 0, 0, slices.Concat(make([]byte, 4), []byte(handler), make([]byte, 13)))
		dinf := boxBytes("dinf", full("dref", 0, 0, append(u32(1), full("url ", 0, 1, nil)...)))
		minf := boxBytes("minf", slices.Concat(header, dinf, makeTable(t, own)))
		traks = append(traks, boxBytes("trak", slices.Concat(
			makeTkhd(t, uint32(i+1), duration), makeEdts(t, edits[i]),
			boxBytes("mdia", slices.Concat(mdhd, hdlr, minf))))...)
	}

	mvhd := make([]byte, 96)
	binary.BigEndian.PutUint32(mvhd[8:], movieTimescale)
	binary.BigEndian.PutUint32(mvhd[12:], clamp32(longest))
	binary.BigEndian.PutUint32(mvhd[16:], 0x10000)    // rate 1.0
	binary.BigEndian.PutUint16(mvhd[20:], 0x100)      // volume 1.0
	binary.BigEndian.PutUint32(mvhd[32:], 0x10000)    // identity matrix
	binary.BigEndian.PutUint32(mvhd[48:], 0x10000)    //
	binary.BigEndian.PutUint32(mvhd[64:], 0x40000000) //
	binary.BigEndian.PutUint32(mvhd[92:], uint32(len(ts)+1))
	return boxBytes("moov", append(full("mvhd", 0, 0, mvhd), traks...))
}

// interleave orders samples so a player can read audio and video together.
func interleave(ts []*track) []chunk {
	type window struct {
		chunk
		index uint64
	}
	var all []window
	for ti, t := range ts {
		var clock uint64
		span := max(uint64(float64(t.timescale)*chunkSeconds), 1)
		for si, s := range t.samples {
			index := clock / span
			if n := len(all); n > 0 && all[n-1].track == ti && all[n-1].index == index {
				all[n-1].count++
			} else {
				all = append(all, window{chunk{track: ti, first: si, count: 1}, index})
			}
			clock += uint64(s.dur)
		}
	}
	slices.SortStableFunc(all, func(a, b window) int { return cmp.Compare(a.index, b.index) })
	out := make([]chunk, len(all))
	for i, w := range all {
		out[i] = w.chunk
	}
	return out
}

func writeOutput(ctx context.Context, out io.Writer, ts []*track, srcs []*source) error {
	for _, t := range ts {
		if len(t.samples) == 0 {
			return fmt.Errorf("mp4mux: track %d has no samples", t.id)
		}
	}
	chunks := interleave(ts)
	ftyp := boxBytes("ftyp", slices.Concat([]byte("isom"), u32(0x200), []byte("isomiso2mp41")))
	const mdatHeader = 16
	// Offsets are fixed-width, so the index has the same size before and after they are known.
	start := uint64(len(ftyp) + len(makeMoov(ts, chunks)) + mdatHeader)
	cursor := start
	for i := range chunks {
		c := &chunks[i]
		c.offset = cursor
		for _, s := range ts[c.track].samples[c.first : c.first+c.count] {
			cursor += uint64(s.size)
		}
	}
	w := bufio.NewWriterSize(out, 256*1024)
	for _, part := range [][]byte{ftyp, makeMoov(ts, chunks), u32(1), []byte("mdat"), u64(cursor - start + mdatHeader)} {
		if _, err := w.Write(part); err != nil {
			return fmt.Errorf("mp4mux: write index: %w", err)
		}
	}
	for _, c := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, s := range ts[c.track].samples[c.first : c.first+c.count] {
			n, err := io.Copy(w, io.NewSectionReader(srcs[c.track].f, s.off, int64(s.size)))
			if err == nil && n != int64(s.size) {
				err = io.ErrUnexpectedEOF
			}
			if err != nil {
				return fmt.Errorf("mp4mux: copy sample: %w", err)
			}
		}
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("mp4mux: write output: %w", err)
	}
	return nil
}
