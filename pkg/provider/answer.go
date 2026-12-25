package provider

import (
	"encoding/json"
	"errors"
	"io"
)

// MaxAnswer is the largest answer of a tracker or a forge Ploeg reads. A page
// of 100 ClickUp tasks repeats every option of every custom field on every
// task, so a page of small tasks takes megabytes.
const MaxAnswer = 16 << 20

// ErrAnswerTooLarge is an answer above MaxAnswer. It is not read at all: the
// first part of a list would look like the whole of it.
var ErrAnswerTooLarge = errors.New("the answer is larger than 16 MiB")

// DecodeAnswer decodes one JSON answer into out.
func DecodeAnswer(body io.Reader, out any) error {
	limited := &io.LimitedReader{R: body, N: MaxAnswer + 1}
	err := json.NewDecoder(limited).Decode(out)
	if limited.N <= 0 {
		return ErrAnswerTooLarge
	}
	return err
}
