// Package gitlabavatar gives a GitLab account that is Ploeg's own the Ploeg
// picture, so a person sees who did something without reading a name.
package gitlabavatar

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

// Picture is docs/brand/mark-tile.svg as a PNG of 192 by 192 pixels, the
// size GitLab asks for.
//
//go:embed ploeg.png
var Picture []byte

// Set gives the account token belongs to the Ploeg picture. GitLab lets an
// account change only its own, so the token must be that account's, with
// scope api. api is the instance's REST root, https://gitlab.example.com/api/v4.
func Set(ctx context.Context, client *http.Client, api, token string) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="avatar"; filename="ploeg.png"`},
		"Content-Type":        {"image/png"},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(Picture); err != nil {
		return err
	}
	if err := form.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(api, "/")+"/user/avatar", &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gitlab answered %d to the account's picture: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return nil
}

// Missing reports whether avatarURL, as GitLab answers it for an account, is
// not a picture somebody uploaded: it is empty, or one Gravatar draws.
func Missing(avatarURL string) bool {
	return !strings.Contains(avatarURL, "/uploads/")
}
