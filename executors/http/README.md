# Venom - Executor HTTP

Step to execute an HTTP request

## Input
In your yaml file, you can use:

```yaml
  - method (optional), default value: GET
  - url mandatory
  - unix_sock (optional)
  - path (optional)
  - query_parameters (optional)
  - body (optional)
  - bodyFile (optional)
  - multipart_form (optional): cannot be combined with body or bodyFile
  - preserve_bodyfile (optional) skip file content interpolation
  - headers (optional)
  - export_curl (optional, default false) include a curl command in result.request.curl
  - proxy (optional): set to use a proxy server for connection to url
  - resolve (optional): array of custom resolver of host and port pair. example: foo.com:443:127.0.0.1
  - ignore_verify_ssl (optional): set to true if you use a self-signed SSL on remote for example
  - basic_auth_user (optional): username to use for HTTP basic authentication
  - basic_auth_password (optional): password to use for HTTP basic authentication
  - no_follow_redirect (optional): indicates that you don't want to follow Location if server returns a Redirect (301/302/...)
  - skip_body: skip the body and bodyjson result
  - skip_headers: skip the headers result
  - tls_client_cert (optional): a chain of certificates to identify the caller, first certificate in the chain is considered as the leaf, followed by intermediates. Setting it enables mutual TLS authentication. Set the PEM content or the path to the PEM file.
  - tls_client_key (optional): private key corresponding to the certificate. Set the PEM content or the path to the PEM file.
  - tls_root_ca (optional): defines additional root CAs to perform the call. Can contain multiple CAs concatenated together. Set the PEM content or the path to the PEM file.

```

```yaml

name: HTTP testsuite
testcases:
- name: get http testcase
  steps:
  - type: http
    method: GET
    url: https://eu.api.ovh.com/1.0/
    assertions:
    - result.body ShouldContainSubstring /dedicated/server
    - result.body ShouldContainSubstring /ipLoadbalancing
    - result.statuscode ShouldEqual 200
    - result.bodyjson.api ShouldBeNil
    - result.bodyjson.apis ShouldNotBeEmpty
    - result.bodyjson.apis.apis0 ShouldNotBeNil
    - result.bodyjson.apis.apis0.path ShouldEqual /allDom

- name: post http multipart
  steps:
  - type: http
    method: POST
    url: https://eu.api.ovh.com/1.0/auth/logout
    multipart_form:
      file: '@./venom.gif'
    assertions:
    - result.statuscode ShouldEqual 401
    vars:
      statuscode:
        from: result.statuscode

- name: post http with body
  steps:
    - type: http
      method: POST
      url: https://httpbin.org/post
      body: |
        {"key": "value"}
      headers:
        Content-Type: application/json
      assertions:
        - result.statuscode ShouldEqual 200
        - result.bodyjson.url ShouldEqual https://httpbin.org/post
      vars:
        statuscode:
          from: result.statuscode
          
- name: post http enhanced assertions
  steps:
  - type: http
    method: POST
    url: https://eu.api.ovh.com/1.0/newAccount/rules
    assertions:
      - result.statuscode ShouldEqual 200
      - result.bodyjson.__Type__ ShouldEqual Array
      # Ensure a minimum of fields are present.
      - result.bodyjson.__Len__ ShouldBeGreaterThanOrEqualTo 8
      # Ensure fields have the right keys.
      - result.bodyjson.bodyjson0 ShouldContainKey fieldName
      - result.bodyjson.bodyjson0 ShouldContainKey mandatory
      - result.bodyjson.bodyjson0 ShouldContainKey regularExpression
      - result.bodyjson.bodyjson0 ShouldContainKey prefix
      - result.bodyjson.bodyjson0 ShouldContainKey examples
      - result.bodyjson.bodyjson0 ShouldNotContainKey lol
      - result.statuscode ShouldNotEqual {{.post-http-multipart.statuscode}}

- name: get http (with options)
  steps:
  - type: http
    method: POST
    url: https://eu.api.ovh.com/1.0
    skip_body: true
    skip_headers: true
    info: request is {{.result.request.method}} {{.result.request.url}} {{.result.request.body}}
    assertions:
      - result.statuscode ShouldEqual 405
      - result.body ShouldBeEmpty
      - result.headers ShouldBeEmpty


```

## Multipart form

`multipart_form` sends the request body as `multipart/form-data`. It cannot be combined with `body` or `bodyFile`.

Each key is a form field. A value is either a single string, or a list of strings
to send the same field name once per item (e.g. a repeated `files` part for a multi-file upload).

A value starting with `@` is the path of a file to upload, resolved from the current
working directory. Append `;type=<content-type>` to set the Content-Type of that part;
it defaults to `application/octet-stream`. This mirrors curl's `-F field=@path;type=...`.

```yaml
- name: upload files
  steps:
  - type: http
    method: POST
    url: https://httpbin.org/post
    multipart_form:
      description: "a plain text field"
      tags:
        - "first"
        - "second"
      files:
        - "@./testdata/report.pdf;type=application/pdf"
        - "@./testdata/notes.txt;type=text/plain"
    assertions:
    - result.statuscode ShouldEqual 200
```

## Output

```
result.request
result.timeseconds
result.statuscode
result.body
result.bodyjson
result.headers
result.err
```
- result.timeseconds: execution duration
- result.request.curl: POSIX shell command when `export_curl` is enabled and the request can be exported
- result.request.method: HTTP method of the request
- result.request.url: HTTP URL of the request
- result.request.body: body content as string
- result.request.form: HTTP form map
- result.request.post_form: HTTP post form map
- result.err: if exists, this field contains error
- result.body: body of HTTP response
- result.bodyjson: body of HTTP response if it's a JSON. You can access json data as result.bodyjson.yourkey for example.
- result.headers: headers of HTTP response
- result.statuscode: Status Code of HTTP response

### Troubleshoot a single step with curl

Run `venom run -v` with `export_curl` and `info` on the step you want to inspect.

```yaml
- type: http
  url: https://example.org
  path: /items
  query_parameters:
    q: red blue
  export_curl: true
  info: "{{.result.request.curl}}"
```

Venom sends the request once and formats the command without running curl.
It expands `info` before checking assertions, so you can still see the command
when the server returns an unexpected status. Transport errors skip `info`.
Binary, multipart and withheld bodies (including preserved body files) have no export.

Copy just the command into a POSIX shell to replay the initial request.
It excludes subsequent redirects. Supply any custom transport settings yourself,
such as proxies, DNS overrides, Unix sockets or TLS certificates.

The command masks URL credentials, declared secrets and sensitive headers
such as `Authorization`, `Proxy-Authorization`, `Cookie` and `X-API-Key`.
Restore masked values locally before running it. Review the URL, headers and
body for undeclared sensitive data before sharing.

### JSON keys

JSON keys are lowercased automatically (eg. use `result.bodyjson.yourkey`, not
`result.bodyjson.YourKey`).

On top of that, if a JSON key contains special characters, they will be translated to underscores.

### JSON arrays

When an HTTP response contains a JSON array, you have to use the following syntax
to access specific key of an array: `result.bodyjson.array_name.array_name_index_in_array.key`

Example if you want to get value of `path` key of *second* element in `apis` array: `result.bodyjson.apis.apis1.path`


## Default assertion

```yaml
result.statuscode ShouldEqual 200
```

## Cookies

Cookies are automatically handled when following a redirect in a single step.
They are not supported between successive steps.
