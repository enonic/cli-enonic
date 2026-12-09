package app

import (
	"encoding/json"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readMultipart(t *testing.T, contentType string, body string) map[string]string {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(strings.NewReader(body), params["boundary"])
	form, err := reader.ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	fields := make(map[string]string)
	for name, values := range form.Value {
		fields[name] = values[0]
	}
	for name, files := range form.File {
		fields[name] = files[0].Filename
	}
	return fields
}

func TestCreateInstallBody_File(t *testing.T) {
	jar := filepath.Join(t.TempDir(), "myapp-1.0.0.jar")
	if err := os.WriteFile(jar, []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}

	baseUrl, contentType, body := createInstallBody(jar, "", false, false, nil)
	if baseUrl != "app/install" {
		t.Errorf("unexpected url %s", baseUrl)
	}
	fields := readMultipart(t, contentType, body.String())
	if fields["file"] != "myapp-1.0.0.jar" {
		t.Errorf("expected the jar as the file part, got %v", fields)
	}
	if _, ok := fields["force"]; ok {
		t.Errorf("force must not be sent unless requested, got %v", fields)
	}

	_, contentType, body = createInstallBody(jar, "", false, true, nil)
	fields = readMultipart(t, contentType, body.String())
	if fields["force"] != "true" {
		t.Errorf("expected force=true, got %v", fields)
	}
}

func TestCreateInstallBody_Url(t *testing.T) {
	baseUrl, contentType, body := createInstallBody("", "https://example.com/app.jar", false, false, nil)
	if baseUrl != "app/installUrl" || contentType != "application/json" {
		t.Errorf("unexpected url %s or content type %s", baseUrl, contentType)
	}
	var params map[string]any
	if err := json.Unmarshal(body.Bytes(), &params); err != nil {
		t.Fatal(err)
	}
	if params["URL"] != "https://example.com/app.jar" {
		t.Errorf("unexpected params %v", params)
	}
	if _, ok := params["force"]; ok {
		t.Errorf("force must not be sent unless requested, got %v", params)
	}

	_, _, body = createInstallBody("", "https://example.com/app.jar", false, true, nil)
	if err := json.Unmarshal(body.Bytes(), &params); err != nil {
		t.Fatal(err)
	}
	if params["force"] != true {
		t.Errorf("expected force=true, got %v", params)
	}
}

func TestInstallResult_ForceRequired(t *testing.T) {
	var result InstallResult
	err := json.Unmarshal([]byte(`{"failure":"Cannot install over codeless application myapp without force","forceRequired":true}`), &result)
	if err != nil {
		t.Fatal(err)
	}
	if !result.ForceRequired || !strings.Contains(result.Failure, "without force") {
		t.Errorf("unexpected result %+v", result)
	}
	var failed InstallResult
	if err := json.Unmarshal([]byte(`{"failure":"Failed to install application"}`), &failed); err != nil {
		t.Fatal(err)
	}
	if failed.ForceRequired {
		t.Error("forceRequired must default to false")
	}
}
