package audiostory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

const audioBucket = "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/"

func TestRecordingKeepsAudioWhenSubtitlesAreOptional(t *testing.T) {
	const jsonl = `{"format":"jsonl","url":"` + audioBucket + `chars"}`
	const srt = `{"format":"srt","url":"` + audioBucket + `lines"}`
	const both = `[` + srt + `,` + jsonl + `]`
	const chars = `{"char":"关","start":0.5,"end":0.7}
{"char":"灯","start":1.3,"end":1.5}`
	const lines = "1\n00:00:00,200 --> 00:00:02,000\n关灯。"
	approved := confirm(Script{VoiceID: voices[0].ID, Delivery: "自然", Segments: []Segment{{Through: 2, Text: "关灯。"}}}, []string{"关", "灯"})
	mp3 := fakeMP3()
	for _, tc := range []struct {
		name, files, jsonl, srt string
		wantStart               int
	}{
		{"omitted", "", "", "", 0},
		{"empty", "[]", "", "", 0},
		{"null", "null", "", "", 0},
		{"invalid-list", `{"unexpected":1}`, "", "", 0},
		{"too-many-files", `[` + srt + `,` + jsonl + `,` + srt + `]`, chars, lines, 0},
		{"unsupported-format", `[{"format":"vtt","url":"` + audioBucket + `unexpected"}]`, "", "", 0},
		{"invalid-host", `[{"format":"srt","url":"https://invalid.example/lines"}]`, "", "", 0},
		{"both-downloads-failed", both, "", "", 0},
		{"invalid-subtitles", both, "not JSON", "not SRT", 0},
		{"timing-outside-audio", `[` + srt + `]`, "", strings.Replace(lines, "02,000", "50,000", 1), 0},
		{"unrelated", both, "bad", strings.Replace(lines, "关灯", "天亮了", 1), 0},
		{"prefer-characters", both, chars, lines, 500},
		{"bad-file-metadata", `[{"format":99},` + srt + `]`, "", lines, 200},
		{"unavailable-jsonl", both, "", lines, 200},
		{"unavailable-srt", both, chars, "", 500},
		{"oversized-jsonl", both, strings.Repeat("x", 1<<20+1), lines, 200},
		{"unmatched-jsonl", both, strings.Replace(chars, "灯", "门", 1), lines, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := `"audios":[{"url":"` + audioBucket + `recording"}]`
			if tc.files != "" {
				content += `,"subtitles":` + tc.files
			}
			store := costcontrol.NewMemoryStore()
			controller, err := costcontrol.New(store, costcontrol.Limits{MaxConcurrent: 1, LeaseDuration: time.Minute}, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			posts, downloads := 0, 0
			audio, err := NewSeedAudio("synthetic", 1000, controller, roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					decodeRecordingRequest(t, r)
					posts++
					if posts > 1 {
						t.Fatal("subtitle failure triggered another generation")
					}
					return reply(200, []byte(`{"content":{`+content+`},"usage":{"duration_ms":21500}}`)), nil
				}
				if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.String(), audioBucket) || r.Header.Get("Authorization") != "" {
					t.Fatal("untrusted download or credentials forwarded")
				}
				downloads++
				if downloads == 1 && r.URL.Path != "/recording" {
					t.Fatal("optional file requested before audio")
				}
				switch r.URL.Path {
				case "/recording":
					return reply(200, mp3), nil
				case "/chars":
					if tc.jsonl == "" {
						return nil, context.DeadlineExceeded
					}
					return reply(200, []byte(tc.jsonl)), nil
				case "/lines":
					if tc.srt == "" {
						return reply(http.StatusForbidden, nil), nil
					}
					return reply(200, []byte(tc.srt)), nil
				default:
					t.Fatal("unexpected download")
					return nil, nil
				}
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := (Engine{Audio: audio}).Generate(t.Context(), approved, func() error { return nil })
			if err != nil || posts != 1 || downloads > 3 || store.RecordedNanos() != 21500 || !bytes.Equal(mp3, got.Audio) || got.DurationMS != 824*1152*1000/44100 {
				t.Fatalf("err=%v calls=%d downloads=%d cost=%d duration=%d", err, posts, downloads, store.RecordedNanos(), got.DurationMS)
			}
			if tc.wantStart == 0 {
				if got.Cues == nil || len(got.Cues) != 0 {
					t.Fatalf("expected an empty cue array, got %#v", got.Cues)
				}
			} else if len(got.Cues) != 2 || got.Cues[0].StartMS != tc.wantStart {
				t.Fatalf("wrong timing source: %+v", got.Cues)
			}
		})
	}
}

func TestRecordingStillRequiresOneIntactAudioFile(t *testing.T) {
	const file = `{"url":"` + audioBucket + `recording"}`
	mp3 := fakeMP3()
	for _, tc := range []struct {
		name, files string
		body        []byte
		want        error
	}{
		{"missing", `[]`, nil, ErrIncomplete},
		{"ambiguous", `[` + file + `,` + file + `]`, nil, ErrIncomplete},
		{"untrusted", `[{"url":"https://invalid.example/recording"}]`, nil, ErrIncomplete},
		{"unavailable", `[` + file + `]`, nil, ErrUnavailable},
		{"corrupt", `[` + file + `]`, []byte("not audio"), ErrIncomplete},
		{"truncated", `[` + file + `]`, mp3[:len(mp3)-1], ErrIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts := 0
			audio, err := NewSeedAudio("synthetic", 1, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					decodeRecordingRequest(t, r)
					posts++
					return reply(200, []byte(`{"content":{"audios":`+tc.files+`}}`)), nil
				}
				if r.URL.String() != audioBucket+"recording" {
					t.Fatal("untrusted audio URL requested")
				}
				if tc.body == nil {
					return reply(403, nil), nil
				}
				return reply(200, tc.body), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := runStory(t.Context(), Engine{Writer: fakeWriter{}, Audio: audio}, sample, func() error { return nil })
			if !errors.Is(err, tc.want) || posts != 1 || len(got.Audio) > 0 {
				t.Fatalf("err=%v posts=%d bytes=%d", err, posts, len(got.Audio))
			}
		})
	}
}

func TestRecordingMixedTakesOmitTheWholeTimeline(t *testing.T) {
	// Each line needs its own take. Repeated content makes an incorrect
	// offset hard to spot by eye, so check the actual timestamps and frames.
	line := strings.Repeat("天气晴", 150)
	script := Script{VoiceID: voices[0].ID, Delivery: "自然"}
	for i := 1; i <= 3; i++ {
		script.Segments = append(script.Segments, Segment{Through: i * 2, Text: line})
	}
	in := Input{Stage: "audio", Weights: []int{225, 225, 225, 225, 225, 225}, Script: &script}
	mp3 := fakeMP3()
	for _, tc := range []struct {
		name    string
		missing []int
	}{
		{"all-timed", nil},
		{"missing-first", []int{1}},
		{"missing-middle", []int{2}},
		{"missing-last", []int{3}},
		{"missing-first-two", []int{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			posts := 0
			audio, err := NewSeedAudio("synthetic-key", 1, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					decodeRecordingRequest(t, r)
					posts++
					if posts > 3 {
						t.Fatal("missing subtitle triggered a fourth generation")
					}
					subs := `,"subtitles":[{"format":"srt","url":"` + audioBucket + `lines"}]`
					if slices.Contains(tc.missing, posts) {
						subs = ""
					}
					return reply(200, []byte(`{"content":{"audios":[{"url":"`+audioBucket+`recording?token=private"}]`+subs+`}}`)), nil
				}
				if r.URL.Path == "/recording" {
					return reply(200, mp3), nil
				}
				return reply(200, []byte("1\n00:00:00,500 --> 00:00:18,000\n"+line)), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := (Engine{Audio: audio}).Generate(t.Context(), in, func() error { return nil })
			if err != nil || posts != 3 || !bytes.Equal(got.Audio, bytes.Repeat(mp3, 3)) || got.DurationMS != 3*824*1152*1000/44100 {
				t.Fatalf("err=%v posts=%d duration=%d", err, posts, got.DurationMS)
			}
			if len(tc.missing) == 0 {
				if len(got.Cues) != 6 || got.Cues[4] != (Cue{Phrase: 4, StartMS: 500 + 2*824*1152*1000/44100}) || logs.Len() != 0 {
					t.Fatalf("timed recording lost its timeline: %+v", got.Cues)
				}
				return
			}
			if got.Cues == nil || len(got.Cues) != 0 {
				t.Fatalf("partial timing escaped: %#v", got.Cues)
			}
			var fields map[string]any
			if json.Unmarshal(logs.Bytes(), &fields) != nil || len(fields) != 4 || fields["msg"] != "journal audio recording without cues" || fields["reason"] != "missing" || fields["time"] == nil || fields["level"] != "INFO" {
				t.Fatal("expected a single diagnostic with only standard log fields and a fixed reason")
			}
		})
	}
}

func TestRecordingRecutsOnlyWhenThereIsTruncationEvidence(t *testing.T) {
	prefix := strings.Repeat("一路向前", 10)
	text := prefix + "终于到站"
	part := take{lines: []line{{end: 1, words: text}}}
	srt := func(words string) []byte { return []byte("1\n00:00:01,000 --> 00:00:15,000\n" + words) }
	jsonl := func(words string) []byte { return []byte(`{"char":"` + words + `","start":1,"end":15}`) }
	mp3 := fakeMP3()
	nearCap := bytes.Repeat(mp3[:417], 360*44100/1152)
	overCap := bytes.Repeat(mp3[:417], 366*44100/1152)
	for _, tc := range []struct {
		name   string
		body   []byte
		subs   *subtitles
		recut  bool
		reason string
	}{
		{"prefix-and-mismatch", mp3, &subtitles{jsonl: jsonl(prefix), srt: srt("无关")}, true, ""},
		{"mismatch-and-prefix", mp3, &subtitles{jsonl: jsonl("无关"), srt: srt(prefix)}, true, ""},
		{"prefix-and-complete", mp3, &subtitles{jsonl: jsonl(prefix), srt: srt(text)}, false, ""},
		{"complete-and-prefix", mp3, &subtitles{jsonl: jsonl(text), srt: srt(prefix)}, false, ""},
		{"unmatched", mp3, &subtitles{srt: srt("无关")}, false, "unaligned"},
		{"near-cap-missing", nearCap, nil, false, "missing"},
		{"near-cap-unavailable", nearCap, &subtitles{}, false, "unavailable"},
		{"near-cap-corrupt-subtitles", nearCap, &subtitles{srt: []byte("bad")}, false, "invalid"},
		{"near-cap-incomplete-transcript", nearCap, &subtitles{srt: srt("一路向前")}, true, ""},
		{"near-cap-complete", nearCap, &subtitles{srt: srt(text)}, false, ""},
		{"over-cap-without-timing", overCap, nil, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var track recording
			err := track.append([]int{44}, part, tc.body, tc.subs, true)
			if tc.recut {
				if err != errTakeLimit || track.samples != 0 || len(track.result.Audio) != 0 || track.untimedReason != "" {
					t.Fatal("did not discard truncated take", err)
				}
				return
			}
			if err != nil || !bytes.Equal(track.result.Audio, tc.body) || track.untimedReason != tc.reason || track.result.Cues == nil || (len(track.result.Cues) == 0) != (tc.reason != "") {
				t.Fatalf("err=%v reason=%q cues=%#v", err, track.untimedReason, track.result.Cues)
			}
		})
	}
}

func TestRecordingCancellationDuringSubtitleDownload(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	audio, err := NewSeedAudio("synthetic", 1, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			decodeRecordingRequest(t, r)
			return reply(200, []byte(`{"content":{"audios":[{"url":"`+audioBucket+`recording"}],"subtitles":[{"format":"jsonl","url":"`+audioBucket+`chars"},{"format":"srt","url":"`+audioBucket+`lines"}]}}`)), nil
		}
		switch r.URL.Path {
		case "/recording":
			return reply(200, fakeMP3()), nil
		case "/chars":
			cancel()
			return nil, context.Canceled
		default:
			t.Fatal("download continued after cancellation")
			return nil, nil
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := runStory(ctx, Engine{Writer: fakeWriter{}, Audio: audio}, sample, func() error { return nil })
	if !errors.Is(err, context.Canceled) || len(got.Audio) != 0 {
		t.Fatal("cancelled recording returned", err)
	}
}
