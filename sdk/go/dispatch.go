package opengent

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func readCheckedBody(resp *http.Response, err error) (*http.Response, []byte, error) {
	if err != nil {
		return nil, nil, err
	}
	if resp == nil {
		return nil, nil, checkResponse(nil, nil)
	}
	var body []byte
	if resp.Body != nil {
		body, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	if err := checkResponse(resp, body); err != nil {
		return nil, nil, err
	}
	return resp, body, nil
}

func doNoContent(resp *http.Response, err error) error {
	_, _, err = readCheckedBody(resp, err)
	return err
}

func doJSON[T any](resp *http.Response, err error) (*T, error) {
	resp, body, err := readCheckedBody(resp, err)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNoContent || !strings.Contains(resp.Header.Get("Content-Type"), "json") {
		return nil, nil
	}
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func doJSONFor[T any](_ *T, resp *http.Response, err error) (*T, error) {
	return doJSON[T](resp, err)
}
