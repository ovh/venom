package http

import (
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ovh/venom"
	"github.com/ovh/venom/interpolate"
)

func generateClientFile(t *testing.T) (string, string) {
	TLSClientKey, err := os.CreateTemp(os.TempDir(), "TLSClientKey.*.key")
	require.NoError(t, err)
	TLSClientKeyFileName := TLSClientKey.Name()
	t.Logf("generating file %q", TLSClientKeyFileName)
	cmd := exec.Command("openssl", "genrsa", "-out", TLSClientKeyFileName, "2048")
	output, err := cmd.CombinedOutput()
	t.Log(string(output))
	require.NoError(t, err)

	TLSClientCert, err := os.CreateTemp(os.TempDir(), "TLSClientCert.*.crt")
	require.NoError(t, err)
	TLSClientCertFilename := TLSClientCert.Name()
	t.Logf("generating file %q", TLSClientCertFilename)
	cmd = exec.Command("openssl", "req", "-batch", "-subj", "/C=GB/ST=Yorks/L=York/O=MyCompany Ltd./OU=IT/CN=mysubdomain.mydomain.com", "-new", "-x509", "-sha256", "-key", TLSClientKeyFileName, "-out", TLSClientCertFilename, "-days", "365")
	output, err = cmd.CombinedOutput()
	t.Log(string(output))
	require.NoError(t, err)

	return TLSClientKeyFileName, TLSClientCertFilename
}

func TestExecutor_TLSOptions_From_File(t *testing.T) {
	TLSClientKeyFileName, TLSClientCertFilename := generateClientFile(t)

	e := Executor{
		IgnoreVerifySSL: true,
		TLSClientCert:   TLSClientCertFilename,
		TLSClientKey:    TLSClientKeyFileName,
		TLSRootCA:       "../../tests/http/tls/digicert-root-ca.crt",
	}
	opts, err := e.TLSOptions(context.Background())
	require.NoError(t, err)
	require.Len(t, opts, 3)
}

func TestExecutor_TLSOptions_From_String(t *testing.T) {
	TLSClientKeyFileName, TLSClientCertFilename := generateClientFile(t)

	TLSClientCert, err := os.ReadFile(TLSClientCertFilename)
	require.NoError(t, err)
	TLSClientKey, err := os.ReadFile(TLSClientKeyFileName)
	require.NoError(t, err)
	TLSRootCA, err := os.ReadFile("../../tests/http/tls/digicert-root-ca.crt")
	require.NoError(t, err)
	e := Executor{
		TLSClientCert: string(TLSClientCert),
		TLSClientKey:  string(TLSClientKey),
		TLSRootCA:     string(TLSRootCA),
	}
	opts, err := e.TLSOptions(context.Background())
	require.NoError(t, err)
	require.Len(t, opts, 2)
}

func TestInterpolation_Of_String(t *testing.T) {
	e := &Executor{
		Method:           "",
		URL:              "http://example.com",
		Path:             "",
		BodyFile:         "tests/http/bodyfile_with_interpolation",
		PreserveBodyFile: false,
		MultipartForm:    nil,
		Headers:          map[string]string{},
	}
	ctx := context.Background()
	keys := make(map[string]string)
	keys["fullName"] = "{{.name}} test"
	keys["name"] = "123"

	ctx = context.WithValue(ctx, venom.ContextKey("vars"), []string{"fullName", "name"})
	for k := range keys {
		ctx = context.WithValue(ctx, venom.ContextKey(fmt.Sprintf("var.%s", k)), keys[k])
	}
	vars := venom.AllVarsFromCtx(ctx)
	fmt.Println("vars: ", vars)
	require.Len(t, vars, 2)
	r, err := e.getRequest(ctx, "../../")
	require.NoError(t, err)
	defer r.Body.Close()

	b, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	fmt.Printf("Output")
	fmt.Println(string(b))
	require.Equal(t, "{\n    \"key\": \"123 test\"\n}", string(b))
}

func TestInterpolation_without_match_Of_String(t *testing.T) {
	e := &Executor{
		Method:           "",
		URL:              "http://example.com",
		Path:             "",
		BodyFile:         "tests/http/bodyfile_with_interpolation",
		PreserveBodyFile: false,
		MultipartForm:    nil,
		Headers:          map[string]string{},
	}
	ctx := context.Background()
	keys := make(map[string]string)
	keys["fullName"] = "{{.name}} test"

	ctx = context.WithValue(ctx, venom.ContextKey("vars"), []string{"fullName"})
	for k := range keys {
		ctx = context.WithValue(ctx, venom.ContextKey(fmt.Sprintf("var.%s", k)), keys[k])
	}

	_, err := e.getRequest(ctx, "../../")
	require.Errorf(t, err, "unable to interpolate file due to unresolved variables {{.name}}")
}

func TestCookieRedirect(t *testing.T) {
	callCount := atomic.Int32{}
	ctx := context.Background()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /set", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name:     "some-cookie",
			Value:    "some-value",
			Path:     "/",
			MaxAge:   100,
			Secure:   false,
			HttpOnly: true,
		})
		w.Header().Set("Location", "/get")
		w.WriteHeader(http.StatusSeeOther)
	})

	mux.HandleFunc("GET /get", func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		cookie, err := r.Cookie("some-cookie")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if cookie.Value != "some-value" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	e := &Executor{}
	res, err := e.Run(ctx, venom.TestStep{
		"method": http.MethodGet,
		"url":    srv.URL,
		"path":   "/set",
	})
	require.NoError(t, err)

	result, ok := res.(Result)
	require.True(t, ok)

	require.Equal(t, result.StatusCode, http.StatusOK)

	require.Equal(t, int32(1), callCount.Load())
}

func TestResponseHeaders_MultipleValues(t *testing.T) {
	ctx := context.Background()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /allow", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Allow", "GET")
		w.Header().Add("Allow", "POST")
		w.Header().Add("Allow", "HEAD")
		w.Header().Add("Allow", "OPTIONS")
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	e := &Executor{}
	res, err := e.Run(ctx, venom.TestStep{
		"method": http.MethodGet,
		"url":    srv.URL,
		"path":   "/allow",
	})
	require.NoError(t, err)

	result, ok := res.(Result)
	require.True(t, ok)

	require.Equal(t, "GET, POST, HEAD, OPTIONS", result.Headers["Allow"])
}

func TestMultipartForm_FileContentType(t *testing.T) {
	tmpFile, err := os.CreateTemp(t.TempDir(), "upload-*.pdf")
	require.NoError(t, err)
	_, err = tmpFile.WriteString("fixture content")
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	cases := []struct {
		name        string
		value       string
		wantContent string
	}{
		{
			name:        "defaults to octet-stream when no type is given",
			value:       "@" + tmpFile.Name(),
			wantContent: "application/octet-stream",
		},
		{
			name:        "honors an explicit ;type= override",
			value:       "@" + tmpFile.Name() + ";type=application/pdf",
			wantContent: "application/pdf",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &Executor{
				MultipartForm: map[string]interface{}{
					"files": tc.value,
				},
			}
			req, err := e.getRequest(context.Background(), "")
			require.NoError(t, err)
			defer req.Body.Close()

			_, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
			require.NoError(t, err)

			mr := multipart.NewReader(req.Body, params["boundary"])
			part, err := mr.NextPart()
			require.NoError(t, err)
			require.Equal(t, tc.wantContent, part.Header.Get("Content-Type"))
			require.Equal(t, filepath.Base(tmpFile.Name()), part.FileName())
		})
	}
}

func TestMultipartForm_RepeatedFileField(t *testing.T) {
	fileA, err := os.CreateTemp(t.TempDir(), "upload-a-*.txt")
	require.NoError(t, err)
	_, err = fileA.WriteString("content a")
	require.NoError(t, err)
	require.NoError(t, fileA.Close())

	fileB, err := os.CreateTemp(t.TempDir(), "upload-b-*.md")
	require.NoError(t, err)
	_, err = fileB.WriteString("content b")
	require.NoError(t, err)
	require.NoError(t, fileB.Close())

	e := &Executor{
		MultipartForm: map[string]interface{}{
			"files": []interface{}{
				"@" + fileA.Name() + ";type=text/plain",
				"@" + fileB.Name() + ";type=text/markdown",
			},
		},
	}
	req, err := e.getRequest(context.Background(), "")
	require.NoError(t, err)
	defer req.Body.Close()

	_, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	require.NoError(t, err)

	mr := multipart.NewReader(req.Body, params["boundary"])

	part1, err := mr.NextPart()
	require.NoError(t, err)
	require.Equal(t, "files", part1.FormName())
	require.Equal(t, filepath.Base(fileA.Name()), part1.FileName())
	require.Equal(t, "text/plain", part1.Header.Get("Content-Type"))
	body1, err := io.ReadAll(part1)
	require.NoError(t, err)
	require.Equal(t, "content a", string(body1))

	part2, err := mr.NextPart()
	require.NoError(t, err)
	require.Equal(t, "files", part2.FormName())
	require.Equal(t, filepath.Base(fileB.Name()), part2.FileName())
	require.Equal(t, "text/markdown", part2.Header.Get("Content-Type"))
	body2, err := io.ReadAll(part2)
	require.NoError(t, err)
	require.Equal(t, "content b", string(body2))

	_, err = mr.NextPart()
	require.ErrorIs(t, err, io.EOF)
}

func TestExportCurlInfo(t *testing.T) {
	const body = "@it's $HOME\nsecond line"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != body || r.Method != http.MethodPost || r.RequestURI != "/items?q=red+blue%26green" ||
			r.Host != "items.example" || r.Header.Get("X-Note") != "it's here" || r.Header.Get("Content-Type") != "" {
			t.Errorf("unexpected request %v, body %q, read error %v", r, data, err)
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	t.Cleanup(srv.Close)

	res, err := (Executor{}).Run(context.Background(), venom.TestStep{
		"method":           "POST",
		"url":              srv.URL,
		"path":             "/items",
		"query_parameters": map[string]string{"q": "red blue&green"},
		"headers":          Headers{"X-Note": "it's here", "Host": "items.example"},
		"body":             body,
		"export_curl":      true,
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, http.StatusUnprocessableEntity, res.(Result).StatusCode)
	vars, err := venom.DumpString(res)
	require.NoError(t, err)
	info, err := interpolate.Do("{{.result.request.curl}}", vars)
	require.NoError(t, err)
	want := `curl --globoff --request 'POST' --url '` + srv.URL + `/items?q=red+blue%26green' --header 'Host: items.example' --header 'X-Note: it'\''s here' --header 'Content-Type:' --data-raw '@it'\''s $HOME
second line'`
	require.Equal(t, want, info)
}

func TestExportCurl(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "body.txt")
	require.NoError(t, os.WriteFile(file, []byte("private"), 0600))
	for _, tc := range []struct {
		name string
		step venom.TestStep
		want string
	}{
		{"disabled", venom.TestStep{}, ""},
		{"default GET", venom.TestStep{"export_curl": true}, "curl --globoff --request 'GET' --url '" + srv.URL + "'"},
		{"HEAD", venom.TestStep{"export_curl": true, "method": "HEAD"}, "curl --globoff --head --url '" + srv.URL + "'"},
		{"preserved file", venom.TestStep{"export_curl": true, "bodyfile": file, "preserve_bodyfile": true}, ""},
		{"multipart", venom.TestStep{"export_curl": true, "multipart_form": map[string]interface{}{"field": "value"}}, ""},
		{"binary", venom.TestStep{"export_curl": true, "headers": Headers{"Content-Type": "application/octet-stream"}, "body": "data"}, ""},
		{"NUL", venom.TestStep{"export_curl": true, "body": "a\x00b"}, ""},
		{"invalid UTF-8", venom.TestStep{"export_curl": true, "body": "\xff"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.step["url"] = srv.URL
			res, err := (Executor{}).Run(context.Background(), tc.step)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.(Result).Request.Curl)
		})
	}
}

func TestCurlCommandMasking(t *testing.T) {
	ctx := context.WithValue(context.Background(), venom.ContextKey("secrets"), []string{"don't share"})
	const original = "https://user:password@example.org/?z=%2f&a=don%27t+share&z=red%20blue"
	r := HTTPRequest{
		Method: "POST",
		URL:    original,
		Header: http.Header{
			"Authorization":       {"Basic private"},
			"Proxy-Authorization": {"Bearer private"},
			"Cookie":              {"id=private"},
			"X-API-Key":           {"private"},
			"Content-Type":        {"text/plain"},
			"X-Note":              {"first", "don't share"},
		},
		Body: "don't share",
	}
	want := "curl --globoff --request 'POST' --url 'https://__hidden__:__hidden__@example.org/?z=%2f&a=__hidden__&z=red%20blue'" +
		" --header 'Authorization: __hidden__' --header 'Content-Type: text/plain' --header 'Cookie: __hidden__'" +
		" --header 'Proxy-Authorization: __hidden__' --header 'X-API-Key: __hidden__'" +
		" --header 'X-Note: first' --header 'X-Note: __hidden__' --data-raw '__hidden__'"
	require.Equal(t, want, r.curlCommand(ctx))
	require.Equal(t, original, r.URL)
	require.Equal(t, "Basic private", r.Header.Get("Authorization"))
	require.Equal(t, "don't share", r.Header["X-Note"][1])
	require.Equal(t, "don't share", r.Body)
}

func TestExportCurlOnFailedStatusAssertion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	t.Cleanup(srv.Close)
	venom.InitTestLogger(t)
	v := venom.New()
	v.Verbose = 1
	v.RegisterExecutorBuiltin(Name, New())
	step := venom.TestStep{
		"type":             Name,
		"url":              srv.URL,
		"path":             "/items",
		"query_parameters": map[string]string{"q": "red blue"},
		"export_curl":      true,
		"info":             "{{.result.request.curl}}",
	}
	ctx, runner, err := v.GetExecutorRunner(context.Background(), step, venom.H{})
	require.NoError(t, err)
	result := venom.TestStepResult{ComputedVars: venom.H{}}
	v.RunTestStep(ctx, runner, &venom.TestCase{}, &result, 0, 0, step)
	require.False(t, result.AssertionsApplied.OK)
	require.Len(t, result.Errors, 1)
	require.Contains(t, result.Errors[0].Value, "result.statuscode ShouldEqual 200")
	require.Equal(t, []string{"curl --globoff --request 'GET' --url '" + srv.URL + "/items?q=red+blue'"}, result.ComputedInfo)
}
