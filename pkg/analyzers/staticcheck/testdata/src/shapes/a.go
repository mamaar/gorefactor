package a

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func two() (string, string) { return "", "" }

func errs() (error, error) { return nil, nil }

func slices() ([]byte, []byte) { return nil, nil }

func ints() (string, int) { return "", 0 }

func floats() (float64, byte, int, int) { return 0, 0, 0, 0 }

func written() (io.Writer, binary.ByteOrder, any) { return nil, nil, nil }

func valued() (context.Context, string, int) { return nil, "", 0 }

func f(enc *json.Encoder, dec *json.Decoder, re *regexp.Regexp, v any) {
	regexp.MatchString(two())
	_ = strings.TrimLeft(two())
	_ = strings.ContainsAny(two())
	strconv.ParseFloat(ints())
	_ = strconv.FormatFloat(floats())
	errors.Is(errs())
	_ = bytes.Equal(slices())
	hex.Encode(slices())
	binary.Write(written())
	context.WithValue(valued())
	time.Parse(two())
	os.Setenv(two())
	(*json.Encoder).Encode(enc, v)
	(*json.Decoder).Decode(dec, &v)
	(*regexp.Regexp).FindAll(re, nil, -1)
}
