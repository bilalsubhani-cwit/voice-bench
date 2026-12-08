package main

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
)

// Audio for the STT simulation: caller lines are spoken by a TTS voice, then sent through a phone line
// (8 kHz, µ-law there and back) so the speech-to-text hears what it hears on a real call.

const phoneRate = 8000

// readWAV returns 16-bit mono samples and the rate. It takes 16-bit and 32-bit float WAV, mono or
// stereo, and a data size the server left open (streamed WAV).
func readWAV(b []byte) ([]int16, int, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV file")
	}
	var format, channels, bits int
	var rate int
	for pos := 12; pos+8 <= len(b); {
		id, size := string(b[pos:pos+4]), int(binary.LittleEndian.Uint32(b[pos+4:pos+8]))
		body := pos + 8
		if size < 0 || body+size > len(b) {
			size = len(b) - body // streamed: the size wasn't known when the header was written
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return nil, 0, errors.New("WAV format block is too short")
			}
			format = int(binary.LittleEndian.Uint16(b[body:]))
			channels = int(binary.LittleEndian.Uint16(b[body+2:]))
			rate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits = int(binary.LittleEndian.Uint16(b[body+14:]))
			if format == 0xFFFE && size >= 26 { // extensible: the real format is in the sub-format
				format = int(binary.LittleEndian.Uint16(b[body+24:]))
			}
		case "data":
			if channels < 1 || rate < 1000 {
				return nil, 0, errors.New("WAV has no usable format block before its audio")
			}
			return wavSamples(b[body:body+size], format, channels, bits), rate, nil
		}
		pos = body + size + size%2
	}
	return nil, 0, errors.New("WAV has no audio")
}

func wavSamples(data []byte, format, channels, bits int) []int16 {
	width := bits / 8
	frame := width * channels
	if frame == 0 || !(format == 1 && bits == 16 || format == 3 && bits == 32) {
		return nil
	}
	out := make([]int16, 0, len(data)/frame)
	for i := 0; i+frame <= len(data); i += frame {
		var sum float64
		for c := range channels {
			at := data[i+c*width:]
			if format == 1 {
				sum += float64(int16(binary.LittleEndian.Uint16(at)))
			} else {
				sum += float64(math.Float32frombits(binary.LittleEndian.Uint32(at))) * 32767
			}
		}
		out = append(out, clamp16(sum/float64(channels)))
	}
	return out
}

func clamp16(v float64) int16 {
	return int16(max(-32768, min(32767, math.Round(v))))
}

// resample changes the rate with a windowed-sinc filter, which also removes what the new rate can't
// carry (so 24 kHz speech brought down to 8 kHz sounds like a phone, not like aliasing).
func resample(in []int16, from, to int) []int16 {
	if from == to || len(in) == 0 {
		return append([]int16(nil), in...)
	}
	ratio := float64(to) / float64(from)
	cutoff := min(1, ratio) * 0.94 // of the input's Nyquist frequency
	const crossings = 12
	half := float64(crossings) / cutoff
	out := make([]int16, int(float64(len(in))*ratio))
	for i := range out {
		t := float64(i) / ratio
		lo, hi := int(math.Ceil(t-half)), int(math.Floor(t+half))
		var sum, weights float64
		for k := max(lo, 0); k <= min(hi, len(in)-1); k++ {
			x := t - float64(k)
			w := cutoff * sinc(cutoff*x) * (0.5 + 0.5*math.Cos(math.Pi*x/half)) // Hann window
			sum += w * float64(in[k])
			weights += w
		}
		if weights != 0 {
			out[i] = clamp16(sum / weights)
		}
	}
	return out
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

// G.711 µ-law, as on a phone line.
func muLawEncode(s int16) byte {
	const bias, clip = 0x84, 32635
	v, sign := int(s), 0
	if v < 0 {
		v, sign = -v, 0x80
	}
	v = min(v, clip) + bias
	exp := 7
	for mask := 0x4000; v&mask == 0 && exp > 0; mask >>= 1 {
		exp--
	}
	return ^byte(sign | exp<<4 | (v>>(exp+3))&0x0F)
}

func muLawDecode(u byte) int16 {
	u = ^u
	v := ((int(u&0x0F) << 3) + 0x84) << ((u >> 4) & 7)
	if u&0x80 != 0 {
		return int16(0x84 - v)
	}
	return int16(v - 0x84)
}

// phoneLine is speech as a call carries it: 8 kHz and through µ-law.
func phoneLine(pcm []int16, rate int) []int16 {
	out := resample(pcm, rate, phoneRate)
	for i, s := range out {
		out[i] = muLawDecode(muLawEncode(s))
	}
	return out
}

// trimQuiet cuts the quiet a TTS voice leaves before and after a line, keeping 30 ms either side, so
// the end of the clip is when the caller stopped speaking.
func trimQuiet(pcm []int16, rate int) []int16 {
	win := max(rate/100, 1) // 10 ms
	level := func(i int) float64 {
		var sum float64
		for _, s := range pcm[i:min(i+win, len(pcm))] {
			sum += float64(s) * float64(s)
		}
		return math.Sqrt(sum / float64(win))
	}
	var peak float64
	for i := 0; i < len(pcm); i += win {
		peak = max(peak, level(i))
	}
	loud := max(peak*0.03, 150) // 30 dB under the loudest part
	first, last := -1, -1
	for i := 0; i < len(pcm); i += win {
		if level(i) > loud {
			if first < 0 {
				first = i
			}
			last = min(i+win, len(pcm))
		}
	}
	if first < 0 {
		return nil
	}
	pad := 3 * win
	return pcm[max(first-pad, 0):min(last+pad, len(pcm))]
}

// lineNoise is the faint hiss of an open line, so quiet isn't digital silence.
func lineNoise(n int) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(rand.IntN(17) - 8)
	}
	return out
}

func pcmBytes(pcm []int16) []byte {
	out := make([]byte, 2*len(pcm))
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(s))
	}
	return out
}
