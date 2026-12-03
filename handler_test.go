package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	uh "github.com/go-http-utils/headers"
	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
)

const body string = `{"message": "Hello World"}`
const conn string = "memory"

func setup(t *testing.T) {
	httpmock.Activate()
	if GetCache(conn) == nil {
		err := RegisterCache(conn, &CacheCnf{Driver: "memory"})
		assert.NoError(t, err)
	}
}

func teardown(t *testing.T) {
	httpmock.DeactivateAndReset()
	err := GetCache(conn).Flush()
	assert.NoError(t, err)
}

func newHandler() http.Handler {
	cnf, _ := NewClientConfig(map[string]interface{}{
		"onliner/krakend-http-cache": map[string]interface{}{
			"ttl":        1,
			"connection": "memory",
		},
	})

	return NewCacheHandler(http.DefaultClient, noopLogger{}).Handle(cnf)
}

func headerFromMap(input map[string]string) http.Header {
	headers := http.Header{}

	for key, value := range input {
		headers.Set(key, value)
	}

	return headers
}

func newRequest(method string, headers map[string]string) *http.Request {
	req, _ := http.NewRequest(method, "/test", nil)
	req.Header = headerFromMap(headers)

	return req
}

func registerResponse(method string, status int, headers map[string]string) {
	responder := httpmock.NewStringResponder(status, body).HeaderSet(headerFromMap(headers))
	httpmock.RegisterResponder(method, "/test", responder)
}

func testClient(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	newHandler().ServeHTTP(rr, req)

	return rr
}

func TestHandle(t *testing.T) {
	setup(t)
	defer teardown(t)

	requests := []struct {
		method    string
		status    int
		callCount int
	}{
		{http.MethodGet, http.StatusContinue, 2},
		{http.MethodGet, http.StatusOK, 1},
		{http.MethodGet, http.StatusNotModified, 2},
		{http.MethodGet, http.StatusBadRequest, 2},
		{http.MethodGet, http.StatusNotFound, 2},
		{http.MethodGet, http.StatusInternalServerError, 2},
		{http.MethodGet, http.StatusServiceUnavailable, 2},
	}

	for _, request := range requests {
		req := newRequest(request.method, nil)
		registerResponse(request.method, request.status, nil)

		rr := testClient(req)
		assert.Equal(t, request.status, rr.Result().StatusCode, "Status code mismatch")
		assert.Equal(t, body, rr.Body.String(), "Body mismatch")

		rr = testClient(req)
		assert.Equal(t, request.status, rr.Result().StatusCode, "Status code mismatch")
		assert.Equal(t, body, rr.Body.String(), "Body mismatch")
		assert.Equal(t, request.callCount, httpmock.GetTotalCallCount())

		httpmock.Reset()
		err := GetCache(conn).Flush()
		assert.NoError(t, err)
	}
}

func TestHandleNotSupportedMethods(t *testing.T) {
	methods := []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, method := range methods {
		req := newRequest(method, nil)
		registerResponse(method, http.StatusOK, nil)

		rr := testClient(req)
		assert.Equal(t, http.StatusNotImplemented, rr.Result().StatusCode, "Status code mismatch")
		assert.Empty(t, rr.Body.String(), "Body mismatch")
	}
}

func TestHandleSetCookie(t *testing.T) {
	setup(t)
	defer teardown(t)

	cookies := []string{"session=first; Path=/; HttpOnly", "preferences=dark; Path=/"}
	responder := httpmock.NewStringResponder(http.StatusCreated, body).HeaderSet(http.Header{
		uh.SetCookie:      cookies,
		"X-Custom-Header": {"first", "second"},
	})
	httpmock.RegisterResponder(http.MethodGet, "/test", responder)

	for i := 0; i < 2; i++ {
		rr := testClient(newRequest(http.MethodGet, nil))
		assert.Equal(t, http.StatusCreated, rr.Result().StatusCode)
		assert.Equal(t, body, rr.Body.String())
		assert.Equal(t, []string{"first", "second"}, rr.Header().Values("X-Custom-Header"))
		if i == 0 {
			assert.Equal(t, cookies, rr.Header().Values(uh.SetCookie))
		} else {
			assert.Empty(t, rr.Header().Values(uh.SetCookie))
		}
	}

	assert.Equal(t, 1, httpmock.GetTotalCallCount())
	cached, err := GetCache(conn).Fetch(cacheKey(newRequest(http.MethodGet, nil), &ClientConfig{}))
	assert.NoError(t, err)
	assert.NotContains(t, cached, uh.SetCookie)
	assert.NotContains(t, cached, "session=first")
	assert.NotContains(t, cached, "preferences=dark")
}

func TestHandleCachedSetCookie(t *testing.T) {
	setup(t)
	defer teardown(t)

	req := newRequest(http.MethodGet, nil)
	key := cacheKey(req, &ClientConfig{})
	cached := "HTTP/1.1 201 Created\r\nSet-Cookie: session=previous; Path=/\r\nSet-Cookie: preferences=old; Path=/\r\nX-Custom-Header: previous\r\nContent-Length: 8\r\n\r\nprevious"
	err := GetCache(conn).Save(key, cached, time.Minute)
	assert.NoError(t, err)

	for i := 0; i < 2; i++ {
		rr := testClient(req)
		assert.Equal(t, http.StatusCreated, rr.Result().StatusCode)
		assert.Equal(t, "previous", rr.Body.String())
		assert.Equal(t, "previous", rr.Header().Get("X-Custom-Header"))
		assert.Empty(t, rr.Header().Values(uh.SetCookie))
	}

	assert.Equal(t, 0, httpmock.GetTotalCallCount())
}

func TestSaveToCacheSetCookieTrailer(t *testing.T) {
	setup(t)
	defer teardown(t)

	res := &http.Response{
		StatusCode:       http.StatusOK,
		Header:           http.Header{uh.SetCookie: {"session=first"}},
		Trailer:          http.Header{uh.SetCookie: {"session=trailer"}, "X-Custom-Trailer": {"preserved"}},
		Body:             io.NopCloser(strings.NewReader(body)),
		ContentLength:    -1,
		TransferEncoding: []string{"chunked"},
		ProtoMajor:       1,
		ProtoMinor:       1,
		Request:          newRequest(http.MethodGet, nil),
	}
	NewCacheHandler(http.DefaultClient, noopLogger{}).saveToCache(res, &ClientConfig{Conn: conn, Ttl: 60})

	cached, err := GetCache(conn).Fetch(cacheKey(res.Request, &ClientConfig{}))
	assert.NoError(t, err)
	assert.NotContains(t, cached, uh.SetCookie)
	assert.NotContains(t, cached, "session=")
	assert.Contains(t, cached, "X-Custom-Trailer: preserved")
	assert.Equal(t, "session=first", res.Header.Get(uh.SetCookie))
	assert.Equal(t, "session=trailer", res.Trailer.Get(uh.SetCookie))
	remaining, err := io.ReadAll(res.Body)
	assert.NoError(t, err)
	assert.Equal(t, body, string(remaining))
	assert.NoError(t, res.Body.Close())
}

func TestHandleStale(t *testing.T) {
	setup(t)
	defer teardown(t)

	req := newRequest(http.MethodGet, nil)
	registerResponse(http.MethodGet, http.StatusOK, nil)

	rr := testClient(req)
	assert.Equal(t, http.StatusOK, rr.Result().StatusCode, "Status code mismatch")
	assert.Equal(t, body, rr.Body.String(), "Body mismatch")

	err := GetCache(conn).Flush()
	assert.NoError(t, err)

	rr = testClient(req)
	assert.Equal(t, http.StatusOK, rr.Result().StatusCode, "Status code mismatch")
	assert.Equal(t, body, rr.Body.String(), "Body mismatch")

	assert.Equal(t, 2, httpmock.GetTotalCallCount())
}

func TestHandleEtag(t *testing.T) {
	setup(t)
	defer teardown(t)

	req := newRequest(http.MethodGet, map[string]string{uh.IfNoneMatch: `W/"foo"`})
	registerResponse(http.MethodGet, http.StatusOK, map[string]string{uh.ETag: `W/"foo"`})

	rr := testClient(req)

	assert.Equal(t, http.StatusNotModified, rr.Result().StatusCode, "Status code mismatch")
	assert.Equal(t, "", rr.Body.String(), "Body mismatch")

	req = newRequest(http.MethodGet, map[string]string{uh.IfNoneMatch: `W/"bar"`})
	rr = testClient(req)

	assert.Equal(t, http.StatusOK, rr.Result().StatusCode, "Status code mismatch")
	assert.Equal(t, body, rr.Body.String(), "Body mismatch")

	assert.Equal(t, 1, httpmock.GetTotalCallCount())
}

func TestHandleHeaders(t *testing.T) {
	setup(t)
	defer teardown(t)

	requests := []struct {
		headers1  map[string]string
		headers2  map[string]string
		callCount int
	}{
		{map[string]string{"X-Custom-Header": "1"}, map[string]string{"x-custom-header": "1"}, 1},
		{map[string]string{"X-Custom-Header": "1"}, map[string]string{"X-Custom-Header": "2"}, 2},
		{map[string]string{"X-Custom-Header": "1"}, map[string]string{"X-Custom-Header": ""}, 2},
		{map[string]string{"X-Custom-Header": "1"}, nil, 2},
	}

	cnf, _ := NewClientConfig(map[string]interface{}{
		"onliner/krakend-http-cache": map[string]interface{}{
			"ttl":        1,
			"connection": "memory",
			"headers":    []string{"X-Custom-Header"},
		},
	})

	handler := NewCacheHandler(http.DefaultClient, noopLogger{}).Handle(cnf)

	for _, request := range requests {
		req := newRequest(http.MethodGet, request.headers1)
		registerResponse(http.MethodGet, http.StatusOK, nil)

		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Result().StatusCode, "Status code mismatch")
		assert.Equal(t, body, rr.Body.String(), "Body mismatch")

		req = newRequest(http.MethodGet, request.headers2)
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Result().StatusCode, "Status code mismatch")
		assert.Equal(t, body, rr.Body.String(), "Body mismatch")

		assert.Equal(t, request.callCount, httpmock.GetTotalCallCount())
		httpmock.Reset()
		err := GetCache(conn).Flush()
		assert.NoError(t, err)
	}
}
