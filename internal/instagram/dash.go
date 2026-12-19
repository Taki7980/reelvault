package instagram

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DASHStream represents a single video or audio representation extracted from an Instagram MPD manifest.
type DASHStream struct {
	URL       string
	MimeType  string
	Codecs    string
	Width     int
	Height    int
	Bandwidth int64
	IsVideo   bool
	IsAudio   bool
}

type mpdDoc struct {
	Periods []mpdPeriod `xml:"Period"`
}

type mpdPeriod struct {
	AdaptationSets []mpdAdaptationSet `xml:"AdaptationSet"`
}

type mpdAdaptationSet struct {
	MimeType        string              `xml:"mimeType,attr"`
	ContentType     string              `xml:"contentType,attr"`
	Representations []mpdRepresentation `xml:"Representation"`
}

type mpdRepresentation struct {
	MimeType  string   `xml:"mimeType,attr"`
	Codecs    string   `xml:"codecs,attr"`
	Width     int      `xml:"width,attr"`
	Height    int      `xml:"height,attr"`
	Bandwidth int64    `xml:"bandwidth,attr"`
	BaseURLs  []string `xml:"BaseURL"`
}

// ParseDASHManifest parses an Instagram video_dash_manifest XML string in pure Go.
func ParseDASHManifest(manifestXML string) ([]DASHStream, error) {
	raw := strings.TrimSpace(manifestXML)
	if raw == "" {
		return nil, fmt.Errorf("empty DASH manifest")
	}
	var doc mpdDoc
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("parse DASH manifest XML: %w", err)
	}
	var out []DASHStream
	for _, period := range doc.Periods {
		for _, as := range period.AdaptationSets {
			for _, rep := range as.Representations {
				if len(rep.BaseURLs) == 0 {
					continue
				}
				u := strings.TrimSpace(html.UnescapeString(rep.BaseURLs[0]))
				if u == "" || (!strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://")) {
					continue
				}
				mime := strings.ToLower(firstNonEmpty(rep.MimeType, as.MimeType))
				ct := strings.ToLower(as.ContentType)
				isVid := strings.HasPrefix(mime, "video/") || ct == "video" || (rep.Width > 0 && rep.Height > 0)
				isAud := strings.HasPrefix(mime, "audio/") || ct == "audio"
				if !isVid && !isAud {
					continue
				}
				out = append(out, DASHStream{
					URL:       u,
					MimeType:  mime,
					Codecs:    strings.TrimSpace(rep.Codecs),
					Width:     rep.Width,
					Height:    rep.Height,
					Bandwidth: rep.Bandwidth,
					IsVideo:   isVid,
					IsAudio:   isAud,
				})
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no HTTP(S) media representations found in DASH manifest")
	}
	return out, nil
}

// BestDASHStreams picks the highest-resolution/bitrate video stream and highest-bitrate audio stream.
func BestDASHStreams(manifestXML string) (video DASHStream, audio DASHStream, ok bool) {
	streams, err := ParseDASHManifest(manifestXML)
	if err != nil {
		return DASHStream{}, DASHStream{}, false
	}
	for _, s := range streams {
		if s.IsVideo {
			if video.URL == "" || dashVideoBetter(s, video) {
				video = s
			}
		} else if s.IsAudio {
			if audio.URL == "" || s.Bandwidth > audio.Bandwidth {
				audio = s
			}
		}
	}
	return video, audio, video.URL != ""
}

func dashVideoBetter(cand, cur DASHStream) bool {
	areaA := int64(cand.Width) * int64(cand.Height)
	areaB := int64(cur.Width) * int64(cur.Height)
	if areaA != areaB {
		return areaA > areaB
	}
	return cand.Bandwidth > cur.Bandwidth
}

// shouldPreferDASH returns true when ffmpeg is available and DASH offers a stream
// when progressive MP4 is absent OR strictly higher resolution than the progressive MP4.
func shouldPreferDASH(sl Slide, ffmpegPath string) (DASHStream, DASHStream, bool) {
	if ffmpegPath == "" || strings.TrimSpace(sl.DashManifest) == "" {
		return DASHStream{}, DASHStream{}, false
	}
	v, a, ok := BestDASHStreams(sl.DashManifest)
	if !ok {
		return DASHStream{}, DASHStream{}, false
	}
	if sl.Primary.URL == "" || !sl.IsVideo {
		return v, a, true
	}
	progArea := int64(sl.Primary.Width) * int64(sl.Primary.Height)
	dashArea := int64(v.Width) * int64(v.Height)
	if dashArea > progArea {
		return v, a, true
	}
	if dashArea == progArea && sl.Primary.Bitrate > 0 && v.Bandwidth > sl.Primary.Bitrate {
		return v, a, true
	}
	return DASHStream{}, DASHStream{}, false
}

// downloadAndMuxDASH downloads separated DASH video (and optional audio) streams to temp files
// inside destPath's directory and remuxes them losslessly into destPath via ffmpeg -c copy.
func (c *Client) downloadAndMuxDASH(
	ctx context.Context,
	ffmpegPath string,
	video, audio DASHStream,
	destPath string,
	onChunk func(doneBytes, totalBytes int64, speedBPS float64),
) (DownloadResult, error) {
	if err := c.ensureDir(filepath.Dir(destPath)); err != nil {
		return DownloadResult{}, err
	}
	vidTmp := destPath + ".dash_video.tmp"
	audTmp := destPath + ".dash_audio.tmp"
	outTmp := destPath + ".dash_mux.part"
	defer func() {
		_ = os.Remove(vidTmp)
		_ = os.Remove(audTmp)
		_ = os.Remove(outTmp)
	}()

	vRes, err := c.DownloadFile(ctx, video.URL, vidTmp, onChunk)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("download DASH video stream: %w", err)
	}
	args := []string{"-y", "-loglevel", "error", "-i", vidTmp}
	if audio.URL != "" {
		if _, aErr := c.DownloadFile(ctx, audio.URL, audTmp, nil); aErr == nil {
			args = append(args, "-i", audTmp, "-c", "copy", "-movflags", "+faststart", outTmp)
		} else {
			args = append(args, "-c", "copy", "-movflags", "+faststart", outTmp)
		}
	} else {
		args = append(args, "-c", "copy", "-movflags", "+faststart", outTmp)
	}

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return DownloadResult{}, fmt.Errorf("ffmpeg DASH mux failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	fi, err := os.Stat(outTmp)
	if err != nil || fi.Size() == 0 {
		return DownloadResult{}, fmt.Errorf("ffmpeg produced empty DASH output (%d video bytes)", vRes.Bytes)
	}
	if err := os.Rename(outTmp, destPath); err != nil {
		return DownloadResult{}, fmt.Errorf("commit muxed DASH file %s: %w", destPath, err)
	}

	sum := ""
	if rf, err := os.Open(destPath); err == nil {
		h := sha256.New()
		bufPtr := copyBufPool.Get().(*[]byte)
		_, _ = io.CopyBuffer(h, rf, *bufPtr)
		copyBufPool.Put(bufPtr)
		_ = rf.Close()
		sum = hex.EncodeToString(h.Sum(nil))
	}
	return DownloadResult{Bytes: fi.Size(), SHA256: sum}, nil
}
