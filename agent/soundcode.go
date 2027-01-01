package main

// The sound's format on its way to the phone. Packets must be small, cost nearly
// nothing and never wait for each other, so each can be played by itself and a lost
// one harms no other. Ten ms take 424 bytes, about 340 kbit/s, and no encoder delay.
//
// This is the sample coding of QOA, the "Quite OK Audio" format. Ported from qoa.h,
// Copyright (c) 2023 Dominic Szablewski, https://phoboslab.org
// SPDX-License-Identifier: MIT
//
// A packet: its number (uint32), which sound it belongs to (uint16, goes up after
// each silence), two spare bytes. Then for left and right the predictor's memory
// (4+4 int16). Then the samples, 20 in 8 bytes, left and right in turn. All big
// endian. web/player.js reads it.

import (
	"encoding/binary"
	"math"
)

const (
	soundSlice  = 20
	soundHead   = 8
	soundPacket = soundHead + 2*16 + soundTicks/soundSlice*2*8
)

var (
	qoaQuant = [17]uint8{7, 7, 7, 5, 5, 3, 3, 1, 0, 0, 2, 2, 4, 4, 6, 6, 6}
	qoaScale = [16]int32{1, 7, 21, 45, 84, 138, 211, 304, 421, 562, 731, 928, 1157, 1419, 1715, 2048}
	qoaRecip [16]int32
	qoaDeq   [16][8]int32
)

func init() {
	for s, f := range qoaScale {
		qoaRecip[s] = (1<<16 + f - 1) / f
		for q, d := range [4]float64{0.75, 2.5, 4.5, 7} {
			v := int32(math.Round(float64(f) * d))
			qoaDeq[s][2*q], qoaDeq[s][2*q+1] = v, -v
		}
	}
}

// predictor guesses the next sample from the last four.
type predictor struct{ hist, weight [4]int32 }

func newPredictor() predictor { return predictor{weight: [4]int32{2: -1 << 13, 3: 1 << 14}} }

func (p *predictor) next() int32 {
	return (p.hist[0]*p.weight[0] + p.hist[1]*p.weight[1] + p.hist[2]*p.weight[2] + p.hist[3]*p.weight[3]) >> 13
}

func (p *predictor) learn(sample, off int32) {
	off >>= 4
	for i, h := range p.hist {
		if h < 0 {
			p.weight[i] -= off
		} else {
			p.weight[i] += off
		}
	}
	p.hist = [4]int32{p.hist[1], p.hist[2], p.hist[3], sample}
}

func qoaDiv(v int32, s int) int32 {
	n := int32((int64(v)*int64(qoaRecip[s]) + 1<<15) >> 16)
	return n + sign(v) - sign(n) // away from zero
}

func sign(v int32) int32 {
	if v > 0 {
		return 1
	}
	return v >> 31
}

// soundCoder turns 10 ms of sound into a packet.
type soundCoder struct {
	pred [2]predictor
	last [2]int // the scale that fitted best, tried first next time
}

func newSoundCoder() *soundCoder {
	return &soundCoder{pred: [2]predictor{newPredictor(), newPredictor()}}
}

func (c *soundCoder) packet(num uint32, sound uint16, pcm []byte) []byte {
	b := make([]byte, 0, soundPacket)
	b = binary.BigEndian.AppendUint32(b, num)
	b = binary.BigEndian.AppendUint16(b, sound)
	b = append(b, 0, 0)
	for _, p := range c.pred {
		for _, v := range p.hist {
			b = binary.BigEndian.AppendUint16(b, uint16(v))
		}
		for _, v := range p.weight {
			b = binary.BigEndian.AppendUint16(b, uint16(v))
		}
	}
	for at := 0; at < soundTicks; at += soundSlice {
		for ch := range 2 {
			var in [soundSlice]int32
			for i := range in {
				in[i] = int32(int16(binary.LittleEndian.Uint16(pcm[(at+i)*soundAlign+2*ch:])))
			}
			b = binary.BigEndian.AppendUint64(b, c.slice(ch, &in))
		}
	}
	return b
}

// slice tries all 16 scales and keeps the closest result.
func (c *soundCoder) slice(ch int, in *[soundSlice]int32) uint64 {
	best := int64(math.MaxInt64)
	var out uint64
	var after predictor
	scale := 0
	for try := range 16 {
		s := (try + c.last[ch]) % 16
		p, bits, off := c.pred[ch], uint64(s), int64(0)
		for _, v := range in {
			guess := p.next()
			q := qoaQuant[min(8, max(-8, qoaDiv(v-guess, s)))+8]
			d := qoaDeq[s][q]
			got := min(math.MaxInt16, max(math.MinInt16, guess+d))
			// Weights that grow too large would overflow.
			w := p.weight
			heavy := max(0, int64((w[0]*w[0]+w[1]*w[1]+w[2]*w[2]+w[3]*w[3])>>18)-0x8ff)
			off += int64(v-got)*int64(v-got) + heavy*heavy
			if off >= best {
				break
			}
			p.learn(got, d)
			bits = bits<<3 | uint64(q)
		}
		if off < best {
			best, out, after, scale = off, bits, p, s
		}
	}
	c.pred[ch], c.last[ch] = after, scale
	return out
}
