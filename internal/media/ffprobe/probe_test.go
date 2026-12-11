package ffprobe

import (
	"errors"
	"testing"

	"newton/internal/domain"
)

func TestParseMediaInfo(t *testing.T) {
	const base = `{
		"format": {"format_name": "mov,mp4", "duration": "12.500", "start_time": "0.000", "bit_rate": "900000"},
		"streams": [
			{"codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080,
			 "r_frame_rate": "30000/1001", "avg_frame_rate": "30000/1001", "duration": "12.500"},
			{"codec_type": "audio", "codec_name": "aac", "channels": 2, "sample_rate": "48000"}
		]
	}`

	tests := []struct {
		name    string
		raw     string
		want    domain.MediaInfo
		wantErr bool
	}{
		{
			name: "cfr with audio",
			raw:  base,
			want: domain.MediaInfo{
				Duration: 12500, Rate: domain.Rate{Num: 30000, Den: 1001},
				Width: 1920, Height: 1080, VideoCodec: "h264",
				AudioCodec: "aac", AudioChannels: 2, SampleRate: 48000,
				Format: "mov,mp4", BitRate: 900000, VideoDuration: 12500,
			},
		},
		{
			name: "vfr is flagged when nominal and average disagree",
			raw: `{"format":{"duration":"4.000"},"streams":[
				{"codec_type":"video","codec_name":"vp9","width":640,"height":360,
				 "r_frame_rate":"30/1","avg_frame_rate":"24000/1001"}]}`,
			want: domain.MediaInfo{
				Duration: 4000, Rate: domain.Rate{Num: 24000, Den: 1001},
				Width: 640, Height: 360, VideoCodec: "vp9",
				VariableFrameRate: true,
			},
		},
		{
			name: "rotation comes from the display matrix",
			raw: `{"format":{"duration":"2.000"},"streams":[
				{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,
				 "r_frame_rate":"30/1","avg_frame_rate":"30/1",
				 "side_data_list":[{"side_data_type":"Display Matrix","rotation":-90}]}]}`,
			want: domain.MediaInfo{
				Duration: 2000, Rate: domain.Rate{Num: 30, Den: 1},
				Width: 1920, Height: 1080, VideoCodec: "h264", Rotation: 270,
			},
		},
		{
			name: "missing duration is zero rather than an error",
			raw: `{"format":{"format_name":"matroska"},"streams":[
				{"codec_type":"video","codec_name":"h264","width":320,"height":180,
				 "r_frame_rate":"25/1","avg_frame_rate":"25/1"}]}`,
			want: domain.MediaInfo{
				Rate: domain.Rate{Num: 25, Den: 1}, Width: 320, Height: 180,
				VideoCodec: "h264", Format: "matroska",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse([]byte(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatal("Parse() succeeded, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(): %v", err)
			}
			if got != tt.want {
				t.Fatalf("Parse() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseRejectsNonVideoSources(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want domain.Code
	}{
		{
			name: "audio only",
			raw:  `{"streams":[{"codec_type":"audio","codec_name":"aac"}]}`,
			want: domain.CodeValidation,
		},
		{
			name: "attached picture is cover art, not video",
			raw: `{"streams":[{"codec_type":"video","codec_name":"mjpeg","width":600,"height":600,
				"r_frame_rate":"1/1","avg_frame_rate":"1/1",
				"disposition":{"attached_pic":1}}]}`,
			want: domain.CodeValidation,
		},
		{
			name: "zero dimensions",
			raw:  `{"streams":[{"codec_type":"video","codec_name":"h264","width":0,"height":0}]}`,
			want: domain.CodeValidation,
		},
		{
			name: "ffprobe error object",
			raw:  `{"error":{"code":-2,"string":"Invalid data found"}}`,
			want: domain.CodeValidation,
		},
		{
			name: "invalid json",
			raw:  `{`,
			want: domain.CodeInternal,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.raw))
			if err == nil {
				t.Fatal("Parse() succeeded, want an error")
			}
			if got := domain.CodeOf(err); got != tt.want {
				t.Fatalf("code = %q, want %q (%v)", got, tt.want, err)
			}
		})
	}
}

func TestParseRejectsUnusableFrameRate(t *testing.T) {
	raw := `{"streams":[{"codec_type":"video","codec_name":"h264","width":320,"height":180,
		"r_frame_rate":"0/0","avg_frame_rate":"0/0"}]}`
	_, err := Parse([]byte(raw))
	if err == nil {
		t.Fatal("Parse() succeeded, want an error")
	}
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want a validation error", err)
	}
}
