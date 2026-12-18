package http

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mitchellh/mapstructure"
	"github.com/ovh/venom"
	"github.com/ovh/venom/interpolate"
	"github.com/ovh/venom/reporting"
	libopenapi "github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/pb33f/libopenapi-validator/errors"
)

// Name of executor
const Name = "http"

// Add a cache for loaded validators
var (
	validatorCache     = make(map[string]validator.Validator)
	validatorCacheLock sync.Mutex
	openapiLogFile     *os.File
	openapiLogMutex    sync.Mutex
)

// New returns a new Executor
func New() venom.Executor {
	return &Executor{}
}

// Headers represents header HTTP for Request
type Headers map[string]string

// Executor struct. Json and yaml descriptor are used for json output
type Executor struct {
	Method            string            `json:"method" yaml:"method"`
	URL               string            `json:"url" yaml:"url"`
	Path              string            `json:"path" yaml:"path"`
	QueryParameters   map[string]string `json:"query_parameters" yaml:"query_parameters" mapstructure:"query_parameters"`
	Body              string            `json:"body" yaml:"body"`
	BodyFile          string            `json:"bodyfile" yaml:"bodyfile"`
	PreserveBodyFile  bool              `json:"preserve_bodyfile" yaml:"preserve_bodyfile" mapstructure:"preserve_bodyfile"`
	MultipartForm     interface{}       `json:"multipart_form" yaml:"multipart_form"`
	Headers           Headers           `json:"headers" yaml:"headers"`
	IgnoreVerifySSL   bool              `json:"ignore_verify_ssl" yaml:"ignore_verify_ssl" mapstructure:"ignore_verify_ssl"`
	BasicAuthUser     string            `json:"basic_auth_user" yaml:"basic_auth_user" mapstructure:"basic_auth_user"`
	BasicAuthPassword string            `json:"basic_auth_password" yaml:"basic_auth_password" mapstructure:"basic_auth_password"`
	SkipHeaders       bool              `json:"skip_headers" yaml:"skip_headers" mapstructure:"skip_headers"`
	SkipBody          bool              `json:"skip_body" yaml:"skip_body" mapstructure:"skip_body"`
	Proxy             string            `json:"proxy" yaml:"proxy" mapstructure:"proxy"`
	Resolve           []string          `json:"resolve" yaml:"resolve" mapstructure:"resolve"`
	NoFollowRedirect  bool              `json:"no_follow_redirect" yaml:"no_follow_redirect" mapstructure:"no_follow_redirect"`
	UnixSock          string            `json:"unix_sock" yaml:"unix_sock" mapstructure:"unix_sock"`
	TLSClientCert     string            `json:"tls_client_cert" yaml:"tls_client_cert" mapstructure:"tls_client_cert"`
	TLSClientKey      string            `json:"tls_client_key" yaml:"tls_client_key" mapstructure:"tls_client_key"`
	TLSRootCA         string            `json:"tls_root_ca" yaml:"tls_root_ca" mapstructure:"tls_root_ca"`
}

// Result represents a step result. Json and yaml descriptor are used for json output
type Result struct {
	TimeSeconds float64     `json:"timeseconds,omitempty" yaml:"timeseconds,omitempty"`
	StatusCode  int         `json:"statuscode,omitempty" yaml:"statuscode,omitempty"`
	Request     HTTPRequest `json:"request,omitempty" yaml:"request,omitempty"`
	Body        string      `json:"body,omitempty" yaml:"body,omitempty"`
	BodyJSON    interface{} `json:"bodyjson,omitempty" yaml:"bodyjson,omitempty"`
	Headers     Headers     `json:"headers,omitempty" yaml:"headers,omitempty"`
	Err         string      `json:"err,omitempty" yaml:"err,omitempty"`
	Systemout   string      `json:"systemout,omitempty" yaml:"systemout,omitempty"`
}

type HTTPRequest struct {
	Method   string      `json:"method,omitempty"`
	URL      string      `json:"url,omitempty"`
	Header   http.Header `json:"header,omitempty"`
	Body     string      `json:"body,omitempty"`
	Form     url.Values  `json:"form,omitempty"`
	PostForm url.Values  `json:"post_form,omitempty"`
}

// ZeroValueResult return an empty implementation of this executor result
func (Executor) ZeroValueResult() interface{} {
	return Result{}
}

// GetDefaultAssertions return default assertions for this executor
func (Executor) GetDefaultAssertions() *venom.StepAssertions {
	return &venom.StepAssertions{Assertions: []venom.Assertion{"result.statuscode ShouldEqual 200"}}
}

// Run execute TestStep
func (Executor) Run(ctx context.Context, step venom.TestStep) (interface{}, error) {
	// transform step to Executor Instance
	var e Executor
	if err := mapstructure.Decode(step, &e); err != nil {
		return nil, err
	}

	// dirty: mapstructure doesn't like decoding map[interface{}]interface{}, let's force manually
	e.MultipartForm = step["multipart_form"]

	result := Result{}

	varsMap := venom.AllVarsFromCtx(ctx)

	// Initialize Headers if it's nil
	if e.Headers == nil {
		e.Headers = make(Headers)
	}

	// Global headers (venom configuration file and testsuite "headers") are sent by every http
	// step unless the step sets the same header itself. Their values are interpolated here, per
	// request, because variables such as venom.testcase and venom.teststep.number do not exist
	// yet when the testsuite variables are first computed.
	var interpolationVars map[string]string
	for name, value := range venom.HeadersFromCtx(ctx) {
		if strings.Contains(value, "{{") {
			if interpolationVars == nil {
				var err error
				if interpolationVars, err = venom.DumpStringPreserveCase(varsMap); err != nil {
					return nil, fmt.Errorf("unable to dump variables to interpolate header %q: %v", name, err)
				}
			}
			interpolated, err := interpolate.Do(value, interpolationVars)
			if err != nil {
				return nil, fmt.Errorf("unable to interpolate header %q: %v", name, err)
			}
			if strings.Contains(interpolated, "{{") {
				venom.Warning(ctx, "header '%s' still contains unresolved variables: %s", name, interpolated)
			}
			value = interpolated
		}
		e.setDefaultHeader(name, value)
		venom.Debug(ctx, "Configured header '%s' with value '%s'", name, value)
	}

	// If authentication format and value are provided, set the Authorization header
	if authFormat, okFormat := varsMap["auth_format"]; okFormat {
		if authValue, okValue := varsMap["auth_value"]; okValue {
			authHeader := fmt.Sprintf("%v %v", authFormat, authValue)
			e.setDefaultHeader("Authorization", authHeader)
			venom.Debug(ctx, "Configured 'Authorization' header")
		}
	}

	// If MultipartForm is detected, remove the Content-Type header, as it may be set automatically
	if e.MultipartForm != nil {
		delete(e.Headers, "Content-Type")
		venom.Debug(ctx, "MultipartForm detected, removed 'Content-Type' header")
	}

	workdir := venom.StringVarFromCtx(ctx, "venom.testsuite.workdir")

	req, err := e.getRequest(ctx, workdir)
	if err != nil {
		return nil, err
	}

	for k, v := range e.Headers {
		req.Header.Set(k, v)
		if strings.ToLower(k) == "host" {
			req.Host = v
		}
	}

	var opts []func(*http.Transport) error
	opts = append(opts, WithProxyFromEnv())

	tlsOptions, err := e.TLSOptions(ctx)
	if err != nil {
		return nil, err
	}
	opts = append(opts, tlsOptions...)

	tr, err := GetTransport(opts...)
	if err != nil {
		return nil, err
	}

	if len(e.Resolve) > 0 && len(e.UnixSock) > 0 {
		return nil, fmt.Errorf("you can't use resolve and unix_sock attributes in the same time")
	}

	if len(e.Resolve) > 0 {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			// resolve can contains foo.com:443:127.0.0.1
			for _, r := range e.Resolve {
				tuple := strings.Split(r, ":")
				if len(tuple) != 3 {
					return nil, fmt.Errorf("invalid value for resolve attribute: %v", e.Resolve)
				}
				if addr == tuple[0]+":"+tuple[1] {
					addr = tuple[2] + ":" + tuple[1]
				}
			}

			dialer := &net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
				DualStack: true,
			}
			return dialer.DialContext(ctx, network, addr)
		}
	} else if len(e.UnixSock) > 0 {
		tr.DialContext = func(_ context.Context, _, _ string) (net.Conn, error) {
			return net.DialUnix("unix", nil, &net.UnixAddr{
				Name: e.UnixSock,
				Net:  "unix",
			})
		}
	}

	if len(e.Proxy) > 0 {
		proxyURL, err := url.Parse(e.Proxy)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(proxyURL)
	}

	// cookie jar can be used with redirects in the same call
	// this doesn't support cross steps cookies.
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}

	client := &http.Client{Transport: tr, Jar: jar}
	if e.NoFollowRedirect {
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}

	cReq := req.Clone(ctx)
	result.Request.Method = cReq.Method
	result.Request.URL = req.URL.String()
	if cReq.Body != nil {
		body, err := cReq.GetBody()
		if err != nil {
			return nil, err
		}
		btes, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		defer cReq.Body.Close()
		result.Request.Body = string(btes)
	}
	result.Request.Header = cReq.Header
	result.Request.Form = cReq.Form
	result.Request.PostForm = cReq.PostForm

	openApiValidation := varsMap["open_api_validation"]
	var openapiValidationErrors []string
	var v validator.Validator
	var vErr error
	if openApiValidation != nil && openApiValidation == "true" {
		// --- OpenAPI request validation ---
		venom.Debug(ctx, "OpenAPI validation: deriving spec path from URL %s", req.URL.String())
		specLocation := varsMap["open_api_specs_location"]
		v, vErr = getValidatorForURL(ctx, specLocation.(string), req.URL)
		if vErr == nil {
			venom.Debug(ctx, "OpenAPI request validator loaded for URL %s", req.URL.String())
			if ok, errs := v.ValidateHttpRequest(req); !ok {
				for _, verr := range errs {
					//venom.Error(ctx, "OpenAPI request validation error: %s", verr.Message)
					openapiValidationErrors = append(openapiValidationErrors, verr.Message)
				}
				// Log request validation errors to file
				logOpenAPIValidationError(ctx, req.URL.String(), req.Method, "Request", errs)
			}
		} else {
			//venom.Error(ctx, "OpenAPI request validator error for URL %s: %v", req.URL.String(), vErr)
			openapiValidationErrors = append(openapiValidationErrors, vErr.Error())
			// Log validator error to file - create a custom validation error
			validatorErr := &errors.ValidationError{
				Message: vErr.Error(),
			}
			logOpenAPIValidationError(ctx, req.URL.String(), req.Method, "Validator", []*errors.ValidationError{validatorErr})
		}
		// ---
	} else {
		venom.Debug(ctx, "OpenAPI validation is disabled")
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		result.Err = err.Error()
		return result, err
	}
	elapsed := time.Since(start)
	result.TimeSeconds = elapsed.Seconds()

	var bb []byte
	if resp.Body != nil {
		defer resp.Body.Close()

		if !e.SkipBody && isBodySupported(resp) {
			var err error
			bb, err = io.ReadAll(resp.Body)
			if err != nil {
				return nil, err
			}
			result.Body = string(bb)

			if isBodyJSONSupported(resp) {
				var m interface{}
				decoder := json.NewDecoder(strings.NewReader(string(bb)))
				decoder.UseNumber()
				if err := decoder.Decode(&m); err == nil {
					result.BodyJSON = m
				}
			}

			result.Systemout = buildResultInfo(&result, resp)
		}
	}

	if !e.SkipHeaders {
		result.Headers = make(map[string]string)
		for k, v := range resp.Header {
			if strings.ToLower(k) == "set-cookie" {
				result.Headers[k] = strings.Join(v, "; ")
			} else {
				result.Headers[k] = strings.Join(v, ", ")
			}
		}
	}

	requestContentType := result.Request.Header.Get("Content-Type")
	// if PreserveBodyFile == true, the body is not interpolated.
	// So, no need to keep it in request here (to re-inject it in vars)
	// this will avoid to be interpolated after in vars too.
	if e.PreserveBodyFile || !isContentTypeSupported(requestContentType) {
		result.Request.Body = ""
	}

	result.StatusCode = resp.StatusCode
	if openApiValidation != nil && openApiValidation == "true" {
		// --- OpenAPI request/response validation ---
		if vErr == nil && resp != nil {
			venom.Debug(ctx, "OpenAPI response validation for URL %s", req.URL.String())
			if ok, errs := v.ValidateHttpResponse(req, resp); !ok {
				// Log response validation errors to file
				logOpenAPIValidationError(ctx, req.URL.String(), req.Method, "Response", errs)
			}
		}
	}
	// ---

	// Collect metrics if enabled
	if metricsCollector := reporting.GetMetricsCollectorFromCtx(ctx); metricsCollector != nil {
		// Normalize endpoint using DPN
		normalizedEndpoint := NormalizeEndpoint(req.URL.Path, req.Method, req.Header.Get("Content-Type"), []byte(e.Body))

		// Record HTTP request metrics with normalized endpoint
		duration := time.Duration(result.TimeSeconds * float64(time.Second))
		metricsCollector.RecordHTTPRequestWithEndpoint(duration, result.StatusCode, req.Method, normalizedEndpoint, nil)
	}

	if len(openapiValidationErrors) > 0 {
		result.Err += "\nOpenAPI validation errors:\n" + strings.Join(openapiValidationErrors, "\n")
	}

	return result, nil
}

// getRequest returns the request correctly set for the current executor
func (e Executor) getRequest(ctx context.Context, workdir string) (*http.Request, error) {
	path := fmt.Sprintf("%s%s", e.URL, e.Path)
	method := e.Method
	if method == "" {
		method = "GET"
	}
	if (e.Body != "" || e.BodyFile != "") && e.MultipartForm != nil {
		return nil, fmt.Errorf("can only use one of 'body', 'body_file' and 'multipart_form'")
	}

	body := &bytes.Buffer{}
	var writer *multipart.Writer
	if e.Body != "" {
		body = bytes.NewBuffer([]byte(e.Body))
	} else if e.BodyFile != "" {
		bodyfilePath := e.BodyFile
		if !filepath.IsAbs(e.BodyFile) {
			// Only join with the workdir with relative path
			bodyfilePath = filepath.Join(workdir, e.BodyFile)
		}
		if _, err := os.Stat(bodyfilePath); !os.IsNotExist(err) {
			temp, err := os.ReadFile(bodyfilePath)
			if err != nil {
				return nil, err
			}
			if e.PreserveBodyFile {
				body = bytes.NewBuffer(temp)
			} else {
				h := venom.AllVarsFromCtx(ctx)
				vars, _ := venom.DumpStringPreserveCase(h)
				str := string(temp)
				upperlimit := len(vars)
				counter := 0
				for {
					if !strings.Contains(str, "{{.") {
						break
					}
					stemp, err := interpolate.Do(str, vars)
					if err != nil {
						return nil, fmt.Errorf("unable to interpolate file %s: %v", path, err)
					}
					if strings.Compare(str, stemp) == 0 && counter > upperlimit {
						r, _ := regexp.Compile(`{{\..*}}`)
						return nil, fmt.Errorf("unable to interpolate file due to unresolved variables %s", strings.Join(r.FindAllString(str, -1), ","))
					}
					str = stemp
					counter++
				}
				body = bytes.NewBufferString(str)
			}
		}
	} else if e.MultipartForm != nil {
		form, ok := e.MultipartForm.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("%T 'multipart_form' should be a map", e.MultipartForm)
		}
		writer = multipart.NewWriter(body)
		for key, v := range form {
			// A key's value is either a single string, or a list of strings to
			// send the same field name multiple times (e.g. a repeated "files"
			// part for a multi-file upload).
			var values []string
			switch t := v.(type) {
			case string:
				values = []string{t}
			case []interface{}:
				for _, item := range t {
					value, ok := item.(string)
					if !ok {
						return nil, fmt.Errorf("'multipart_form' list values must be strings, got %T", item)
					}
					values = append(values, value)
				}
			default:
				return nil, fmt.Errorf("'multipart_form' values must be a string or a list of strings, got %T", v)
			}
			for _, value := range values {
				if err := writeMultipartField(writer, key, value); err != nil {
					return nil, err
				}
			}
		}
		if err := writer.Close(); err != nil {
			return nil, err
		}
	}

	if len(e.QueryParameters) > 0 {
		baseURL, err := url.Parse(path)
		if err != nil {
			return nil, fmt.Errorf("unable to parse url %s: %v", path, err)
		}
		params := url.Values{}
		for k, v := range e.QueryParameters {
			params.Add(k, v)
		}
		baseURL.RawQuery = params.Encode()
		path = baseURL.String()
	}

	req, err := http.NewRequest(method, path, body)
	if err != nil {
		return nil, err
	}

	if len(e.BasicAuthUser) > 0 || len(e.BasicAuthPassword) > 0 {
		req.SetBasicAuth(e.BasicAuthUser, e.BasicAuthPassword)
	}

	if writer != nil {
		req.Header.Set("Content-Type", writer.FormDataContentType())
	}
	return req, err
}

// quoteEscaper mirrors the unexported escaper mime/multipart uses internally
// for CreateFormFile, since CreatePart requires callers to escape headers themselves.
var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

func escapeQuotes(s string) string {
	return quoteEscaper.Replace(s)
}

// writeMultipartField writes a single multipart_form value under key. A value
// prefixed with "@" is treated as a file to attach (since you could also post
// regular data in the body); otherwise it's written as a plain form field.
func writeMultipartField(writer *multipart.Writer, key, value string) error {
	// todo: how can we be sure the @ is not the value we wanted to use ?
	if strings.HasPrefix(value, "@") {
		filePath := value[1:]
		contentType := "application/octet-stream"
		// Mirrors curl's `-F field=@path;type=content/type` syntax, since
		// multipart.Writer.CreateFormFile hardcodes application/octet-stream
		// and can't be overridden, which some servers reject via Content-Type
		// allow-lists.
		if idx := strings.LastIndex(filePath, ";type="); idx != -1 {
			contentType = filePath[idx+len(";type="):]
			filePath = filePath[:idx]
		}
		if _, err := os.Stat(filePath); !os.IsNotExist(err) {
			header := textproto.MIMEHeader{}
			header.Set("Content-Disposition", multipart.FileContentDisposition(key, filepath.Base(filePath)))
			header.Set("Content-Type", contentType)
			part, err := writer.CreatePart(header)
			if err != nil {
				return err
			}
			return writeFile(part, filePath)
		}
	}
	return writer.WriteField(key, value)
}

// writeFile writes the content of the file to an io.Writer
func writeFile(part io.Writer, filename string) error {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = io.Copy(part, file)
	return err
}

func parseContentType(contentType string) string {
	parsed, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return contentType
	}
	return parsed
}

// given https://developer.mozilla.org/fr/docs/Web/HTTP/Basics_of_HTTP/MIME_types/Common_types
func isBodySupported(resp *http.Response) bool {
	contentType := resp.Header.Get("Content-Type")
	return isContentTypeSupported(contentType)
}

func isContentTypeSupported(contentType string) bool {
	contentType = parseContentType(contentType)
	switch {
	case strings.HasSuffix(contentType, "+json"):
		return true
	case strings.HasPrefix(contentType, "image/"), strings.HasPrefix(contentType, "audio/"), strings.HasPrefix(contentType, "video/"),
		strings.HasPrefix(contentType, "font/"), strings.HasPrefix(contentType, "application/vnd."):
		return false
	case strings.HasPrefix(contentType, "application/"):
		x := strings.SplitN(contentType, "/", 2)[1]
		switch x {
		case "octet-stream", "x-abiword", "vnd.amazon.ebook", "x-bzip", "x-bzip2", "x-csh", "msword", "epub+zip", "java-archive", "ogg", "pdf",
			"x-rar-compressed", "rtf", "x-sh", "x-shockwave-flash", "x-tar", "zip", "x-7z-compressed":
			return false
		}
	case strings.Contains(contentType, "multipart/form-data"):
		return false
	}
	return true
}

func isBodyJSONSupported(resp *http.Response) bool {
	contentType := parseContentType(resp.Header.Get("Content-Type"))
	return strings.Contains(contentType, "application/json") || strings.HasSuffix(contentType, "+json")
}

// setDefaultHeader is a utility function to set a default header if it's not already present
func (e Executor) setDefaultHeader(headerName, defaultValue string) {
	for name := range e.Headers {
		if strings.EqualFold(name, headerName) {
			return
		}
	}
	e.Headers[headerName] = defaultValue
}

func (e Executor) TLSOptions(ctx context.Context) ([]func(*http.Transport) error, error) {
	var opts []func(*http.Transport) error

	if e.IgnoreVerifySSL {
		opts = append(opts, WithTLSInsecureSkipVerify(true))
	}

	workdir := venom.StringVarFromCtx(ctx, "venom.testsuite.workdir")

	if e.TLSRootCA != "" {
		TLSRootCAFilepath := e.TLSRootCA
		if !filepath.IsAbs(e.TLSRootCA) {
			TLSRootCAFilepath = filepath.Join(workdir, e.TLSRootCA)
		}
		var TLSRootCA []byte
		if _, err := os.Stat(TLSRootCAFilepath); err == nil {
			TLSRootCA, err = os.ReadFile(TLSRootCAFilepath)
			if err != nil {
				return nil, fmt.Errorf("unable to read TLSRootCA from file %s", TLSRootCAFilepath)
			}
		} else {
			TLSRootCA = []byte(e.TLSRootCA)
		}
		opts = append(opts, WithTLSRootCA(ctx, TLSRootCA))
	}

	var TLSClientCert, TLSClientKey []byte
	if e.TLSClientCert != "" {
		TLSClientCertFilepath := e.TLSClientCert
		if !filepath.IsAbs(e.TLSClientCert) {
			TLSClientCertFilepath = filepath.Join(workdir, e.TLSClientCert)
		}
		if _, err := os.Stat(TLSClientCertFilepath); err == nil {
			TLSClientCert, err = os.ReadFile(TLSClientCertFilepath)
			if err != nil {
				return nil, fmt.Errorf("unable to read TLSClientCert from file %s", TLSClientCertFilepath)
			}
		} else {
			TLSClientCert = []byte(e.TLSClientCert)
		}
	}

	if e.TLSClientKey != "" {
		TLSClientKeyFilepath := e.TLSClientKey
		if !filepath.IsAbs(e.TLSClientKey) {
			TLSClientKeyFilepath = filepath.Join(workdir, e.TLSClientKey)
		}
		if _, err := os.Stat(TLSClientKeyFilepath); err == nil {
			TLSClientKey, err = os.ReadFile(TLSClientKeyFilepath)
			if err != nil {
				return nil, fmt.Errorf("unable to read TLSClientKey from file %s", TLSClientKeyFilepath)
			}
		} else {
			TLSClientKey = []byte(e.TLSClientKey)
		}
	}

	if len(TLSClientCert) > 0 && len(TLSClientKey) > 0 {
		cert, err := tls.X509KeyPair(TLSClientCert, TLSClientKey)
		if err != nil {
			return nil, fmt.Errorf("failed to parse x509 mTLS certificate or key: %s", err)
		}
		opts = append(opts, WithTLSClientAuth(cert))
	}

	return opts, nil
}

func buildResultInfo(result *Result, resp *http.Response) string {
	var body string
	if result.BodyJSON != nil {
		jsonString, err := json.Marshal(result.BodyJSON)
		if err != nil {
			return fmt.Sprintf("Error marshaling JSON: %s", err.Error())
		}
		body = string(jsonString)
	} else {
		body = result.Body
	}

	return fmt.Sprintf(`===== Result Info =====
		Method:     %s
		URL:        %s
		Body:       %s
		======================`,
		resp.Request.Method,
		resp.Request.URL,
		body)
}

// mapURLToSpecPath maps a request URL to an OpenAPI spec file path
func mapURLToSpecPath(specLocation string, u *url.URL) string {
	// Extract the service from the path: /{service}/...
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) > 0 && parts[0] != "" {
		service := parts[0]
		return filepath.Join(specLocation, service+".json")
	}
	// If no service found, return empty string (or handle as needed)
	return ""
}

// getValidatorForURL loads (and caches) a validator for the given URL
func getValidatorForURL(ctx context.Context, specLocation string, u *url.URL) (validator.Validator, error) {
	specPath := mapURLToSpecPath(specLocation, u)
	venom.Debug(ctx, "OpenAPI spec %s found for URL %s", specPath, u.String())
	validatorCacheLock.Lock()
	defer validatorCacheLock.Unlock()
	if v, ok := validatorCache[specPath]; ok {
		return v, nil
	}
	specBytes, err := os.ReadFile(specPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read OpenAPI spec: %w", err)
	}
	doc, docErrs := libopenapi.NewDocument(specBytes)
	if docErrs != nil {
		return nil, fmt.Errorf("failed to parse OpenAPI spec: %v", docErrs)
	}
	v, vErrs := validator.NewValidator(doc)
	if vErrs != nil && len(vErrs) > 0 {
		return nil, fmt.Errorf("failed to create OpenAPI validator: %v", vErrs)
	}
	validatorCache[specPath] = v
	return v, nil
}

// logOpenAPIValidationError logs OpenAPI validation errors to a file
func logOpenAPIValidationError(ctx context.Context, url string, method string, errorType string, errors []*errors.ValidationError) {
	openapiLogMutex.Lock()
	defer openapiLogMutex.Unlock()

	// Initialize log file if not already done
	if openapiLogFile == nil {

		workdir := venom.StringVarFromCtx(ctx, "venom.outputdir")
		logPath := filepath.Join(workdir, "openapi_validation_errors.log")
		venom.Debug(ctx, "OpenAPI logPath: %v", logPath)
		var err error
		openapiLogFile, err = os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			venom.Error(ctx, "Failed to open OpenAPI validation log file: %v", err)
			return
		}
	}

	// Create timestamp
	timestamp := time.Now().Format("2006-01-02 15:04:05")

	// Write log entry

	logEntry := fmt.Sprintf("%s [%s] [%s] %s %s-  %s validation errors:\n",
		timestamp,
		ctx.Value(venom.ContextKey("testsuite")),
		ctx.Value(venom.ContextKey("testcase")),
		method, url, errorType)
	for _, err := range errors {
		logEntry += fmt.Sprintf("  - %+v\n", err)
	}
	if _, err := openapiLogFile.WriteString(logEntry); err != nil {
		venom.Error(ctx, "Failed to write to OpenAPI validation log file: %v", err)
	}

	// Flush to ensure immediate write
	if err := openapiLogFile.Sync(); err != nil {
		venom.Error(ctx, "Failed to sync OpenAPI validation log file: %v", err)
	}
}
