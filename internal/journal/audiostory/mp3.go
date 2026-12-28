package audiostory

import (
	"bytes"
	"encoding/binary"
)

// Seed Audio MP3 output is MPEG-1 Layer III at 44.1 kHz. Count complete
// frames instead of guessing from the billed duration. This also catches
// truncated downloads before a partial result can enter the user's cache.
type mp3Part struct {
	tags, frames     []byte
	samples, bitrate int
}

func parseMP3(raw []byte) (mp3Part, error) {
	data := raw
	var part mp3Part
	if len(data) >= 10 && bytes.HasPrefix(data, []byte("ID3")) {
		n := 0
		for _, v := range data[6:10] {
			if v > 127 {
				return mp3Part{}, ErrIncomplete
			}
			n = (n << 7) | int(v)
		}
		n += 10
		if n > len(data) {
			return mp3Part{}, ErrIncomplete
		}
		part.tags, data = data[:n], data[n:]
	}
	part.frames = data
	var declared int
	hasHeader := false
	for len(data) > 0 {
		if len(data) < 4 || data[0] != 0xff || data[1]&0xfe != 0xfa || data[2]&12 != 0 || data[3]>>6 == 3 {
			return mp3Part{}, ErrIncomplete
		}
		kbps := [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}[data[2]>>4]
		n := 144000*kbps/44100 + int((data[2]>>1)&1)
		if kbps == 0 || n > len(data) {
			return mp3Part{}, ErrIncomplete
		}
		if len(data) == len(part.frames) && n >= 48 && (string(data[36:40]) == "Info" || string(data[36:40]) == "Xing") {
			if hasHeader {
				return mp3Part{}, ErrIncomplete
			}
			hasHeader = true
			if binary.BigEndian.Uint32(data[40:44])&1 != 0 {
				declared = int(binary.BigEndian.Uint32(data[44:48]))
			}
			part.frames = data[n:]
		} else {
			if part.bitrate == 0 {
				part.bitrate = kbps
			}
			if part.bitrate != kbps {
				part.bitrate = -1
			}
			part.samples += 1152
		}
		data = data[n:]
	}
	if part.samples < 4410 || (declared != 0 && declared != part.samples/1152) {
		return mp3Part{}, ErrIncomplete
	}
	return part, nil
}

type recording struct {
	result           Result
	untimedReason    string
	samples, bitrate int
}

func (r *recording) append(weights []int, t take, raw []byte, subs *subtitles, single bool) error {
	part, err := parseMP3(raw)
	if err != nil {
		return err
	}
	duration := part.samples * 1000 / 44100
	if duration > 365_000 {
		return errTakeLimit
	}
	cues, err := align(weights, t, subs, duration)
	// Near the provider cutoff, retain the existing recut for a parsed
	// transcript that fails the script check. Missing timings alone never
	// justify another paid generation.
	if err == errMissingTail || duration >= 355_000 && err == ErrIncomplete {
		return errTakeLimit
	}
	// A start-only timeline cannot end the preceding highlight inside a
	// gap. Once any accepted take lacks timing, omit it for the whole batch.
	if err != nil && r.untimedReason == "" {
		r.untimedReason = subs.failureReason(err)
		r.result.Cues = []Cue{}
	}
	if r.untimedReason == "" {
		for _, cue := range cues {
			// Recutting a single very long spoken phrase must not duplicate its cursor.
			if n := len(r.result.Cues); len(cues) == 1 && n > 0 && cue.Phrase == r.result.Cues[n-1].Phrase {
				continue
			}
			cue.StartMS += r.samples * 1000 / 44100
			r.result.Cues = append(r.result.Cues, cue)
		}
	}
	if single {
		r.result.Audio = raw
	} else {
		// An Info/Xing header describes a single clip. For multiple CBR clips
		// preserve the leading ID3 metadata and all audio frames, without
		// retaining stale per-take seek tables or transcoding the performance.
		if r.samples == 0 {
			r.bitrate = part.bitrate
			r.result.Audio = append(r.result.Audio, part.tags...)
		}
		if r.bitrate < 1 || r.bitrate != part.bitrate {
			return ErrIncomplete
		}
		r.result.Audio = append(r.result.Audio, part.frames...)
	}
	r.samples += part.samples
	r.result.DurationMS = r.samples * 1000 / 44100
	if r.result.DurationMS > maxResponseMS || len(r.result.Audio) > maxMP3 {
		return ErrTooLong
	}
	return nil
}
