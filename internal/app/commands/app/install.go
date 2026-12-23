package app

import (
	"bytes"
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/util"
	"encoding/json"
	"fmt"
	"github.com/pkg/errors"
	"github.com/urfave/cli"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// OVERWRITE_FLAG sends XP's force: without it XP refuses to install over what exists as nodes only, a codeless application
// (its descriptor and schema are replaced) or an application whose schema was modified through the schema API after it
// was installed (the modifications are lost). The flag is shared with 'project install'.
var OVERWRITE_FLAG = cli.BoolFlag{
	Name:  "overwrite",
	Usage: "Install over a codeless application, or an application whose schema was modified after it was installed, replacing its descriptor and schema",
}

var Install = cli.Command{
	Name:    "install",
	Aliases: []string{"i"},
	Usage:   "Install an application from URL or file",
	Flags: common.WithBetaCompat(append([]cli.Flag{
		cli.StringFlag{
			Name:  "url",
			Usage: "The URL of the application",
		},
		cli.StringFlag{
			Name:  "file",
			Usage: "Application file",
		},
		cli.StringFlag{
			Name: "sha512",
			Usage: "SHA-512 checksum of the application at --url, in hex. The server refuses the application " +
				"when what it downloads does not match",
		},
		OVERWRITE_FLAG,
		common.FORCE_FLAG,
	}, common.AUTH_AND_TLS_FLAGS...)),
	Action: func(c *cli.Context) error {
		if err := validateSha512(c); err != nil {
			return cli.NewExitError(err.Error(), 1)
		}

		file, url := ensureURLOrFileFlag(c)

		return InstallExitError(installApp(c, file, url))
	},
}

// InstallExitError is the error a command ends with after an installation: nil when the application was installed,
// otherwise exit status 1 without a message, the failure having been reported already
func InstallExitError(result InstallResult) error {
	if result.Failure != "" {
		return cli.NewExitError("", 1)
	}
	return nil
}

func installApp(c *cli.Context, file, url string) InstallResult {
	overwrite := c.Bool(OVERWRITE_FLAG.Name)
	result := sendInstallRequest(c, file, url, overwrite)

	if result.ForceRequired && !overwrite {
		// XP refuses to replace what exists as nodes only (see OVERWRITE_FLAG); the same request with force installs
		fmt.Fprintln(os.Stderr, result.Failure)
		if common.IsForceMode(c) {
			fmt.Fprintf(os.Stderr, "Run with --%s to install over it.\n", OVERWRITE_FLAG.Name)
		} else if util.PromptBool("Install over it", false) {
			result = sendInstallRequest(c, file, url, true)
		}
	} else if fail := result.Failure; fail != "" {
		fmt.Fprintln(os.Stderr, fail)
	}
	if result.Failure == "" {
		fmt.Fprintln(os.Stderr, "Done")
	}
	fmt.Fprintln(os.Stdout, util.PrettyPrintJSON(result))

	return result
}

func sendInstallRequest(c *cli.Context, file, url string, force bool) InstallResult {
	server := common.ServerApis(c)
	req := createInstallRequest(c, file, url, server, force)

	target := file
	if target == "" {
		target = url
	}
	resp := common.SendRequest(c, req, fmt.Sprintf("Installing \"%s\"", target))

	if server {
		return parseServerInstallResponse(resp)
	}
	var result InstallResult
	common.ParseResponse(resp, &result)
	return result
}

// parseServerInstallResponse reads the answer of the management API to an installation: the installed application,
// or the refusal to install over what exists as nodes only, which the management API answers with 409 Conflict and
// the legacy endpoint reports as forceRequired; see OVERWRITE_FLAG
func parseServerInstallResponse(resp *http.Response) InstallResult {
	var result InstallResult
	var info ApplicationInfo
	enonicErr, err := common.ParseResponseCustom(resp, &info)
	if enonicErr != nil && resp.StatusCode == http.StatusConflict {
		result.Failure = enonicErr.Message
		result.ForceRequired = true
		return result
	}
	common.ExitOnResponseError(enonicErr, err)
	result.ApplicationInstalledJson.Application = info.installed()
	return result
}

func InstallFromFile(c *cli.Context, file string) InstallResult {
	return installApp(c, file, "")
}

func InstallFromUrl(c *cli.Context, url string) InstallResult {
	return installApp(c, "", url)
}

// sha512Flag is the --sha512 checksum as given, empty when not given. The server judges the value
func sha512Flag(c *cli.Context) string {
	return c.String("sha512")
}

// validateSha512 refuses a checksum given without --url or with --file: the CLI uploads a --file itself,
// so there is nothing for the server to check
func validateSha512(c *cli.Context) error {
	if !c.IsSet("sha512") {
		return nil
	}
	if strings.TrimSpace(c.String("url")) == "" {
		return errors.New("--sha512 is the checksum of the application at --url, and needs --url")
	}
	if strings.TrimSpace(c.String("file")) != "" {
		return errors.New("--sha512 cannot be used with --file")
	}
	return nil
}

func ensureURLOrFileFlag(c *cli.Context) (string, string) {
	urlString := strings.TrimSpace(c.String("url"))
	fileString := strings.TrimSpace(c.String("file"))

	if urlString == "" && fileString == "" || fileString != "" {
		return ensureFileFlag(c), ""
	} else {
		return "", ensureURLFlag(c)
	}
}

func ensureURLFlag(c *cli.Context) string {
	force := common.IsForceMode(c)
	urlValidator := func(val interface{}) error {
		str := val.(string)
		if len(strings.TrimSpace(str)) == 0 {
			if force {
				fmt.Fprintln(os.Stderr, "URL can not be empty in non-interactive mode.")
				os.Exit(1)
			}
			return errors.New("URL can not be empty")
		} else {
			if _, err := url.ParseRequestURI(str); err != nil {
				if force {
					fmt.Fprintf(os.Stderr, "URL '%s' is not valid", str)
					os.Exit(1)
				}
				return errors.Errorf("URL '%s' is not valid: ", str)
			}
			return nil
		}
	}

	return util.PromptString("Enter URL", c.String("url"), "", urlValidator)
}

func ensureFileFlag(c *cli.Context) string {
	return util.PromptProjectJar(c.String("file"), common.IsForceMode(c))
}

// createInstallRequest is the install request: server picks the server APIs (XP 8.2 and later) over the legacy
// endpoints, force is XP's force (see OVERWRITE_FLAG), and the --sha512 checksum goes along with a --url
func createInstallRequest(c *cli.Context, filePath, urlParam string, server, force bool) *http.Request {
	var sha512 *string
	if c.IsSet("sha512") {
		checksum := sha512Flag(c)
		sha512 = &checksum
	}
	baseUrl, contentType, body := createInstallBody(filePath, urlParam, server, force, sha512)
	req := common.CreateRequest(c, "POST", baseUrl, body)
	req.Header.Set("Content-Type", contentType)
	return req
}

// createInstallBody builds the body of the install request: a multipart form with the jar (and the force field when
// set) for app/install, a JSON document with the URL (and force, and the sha512 checksum when given) for
// app/installUrl. With server, the server API paths are used instead.
func createInstallBody(filePath, urlParam string, server, force bool, sha512 *string) (baseUrl, contentType string, body *bytes.Buffer) {
	body = new(bytes.Buffer)

	if filePath != "" {
		baseUrl = "app/install"
		if server {
			baseUrl = common.ServerApiPath("app", "install")
		}

		file, err := os.Open(filePath)
		util.Fatal(err, "Error opening file:")
		defer file.Close()

		writer := multipart.NewWriter(body)
		part, _ := writer.CreateFormFile("file", filepath.Base(file.Name()))
		io.Copy(part, file)
		if force {
			writer.WriteField("force", "true")
		}
		contentType = writer.FormDataContentType()
		writer.Close()
	} else if urlParam != "" {
		baseUrl = "app/installUrl"
		if server {
			baseUrl = common.ServerApiPath("app", "pull")
		}
		contentType = "application/json"
		params := map[string]any{
			"URL": urlParam,
		}
		if sha512 != nil {
			params["sha512"] = *sha512
		}
		if force {
			params["force"] = true
		}
		json.NewEncoder(body).Encode(params)
	} else {
		panic("Either file or URL is required")
	}
	return baseUrl, contentType, body
}

type InstallResult struct {
	ApplicationInstalledJson struct {
		Application InstalledApplication
	}
	Failure string
	// ForceRequired is set by XP when the installation was refused because it replaces what exists as nodes only;
	// the same request with force installs, see OVERWRITE_FLAG. Left out of the output when not set, as XP leaves it out
	ForceRequired bool `json:",omitempty"`
}

type InstalledApplication struct {
	DisplayName      string
	Key              string
	Deletable        bool
	Editable         bool
	Local            bool
	MaxSystemVersion string
	MinSystemVersion string
	InstalledTime    time.Time `json:",omitzero"`
	ModifiedTime     time.Time
	State            string
	Url              string
	VendorName       string
	VendorUrl        string
	Version          string
	// Codeless is set for an application installed from a jar without a manifest, see OVERWRITE_FLAG
	Codeless bool
}

func (info ApplicationInfo) installed() InstalledApplication {
	app := info.application()
	return InstalledApplication{
		DisplayName:      app.DisplayName,
		Key:              app.Key,
		Local:            app.Local,
		MaxSystemVersion: app.MaxSystemVersion,
		MinSystemVersion: app.MinSystemVersion,
		InstalledTime:    app.InstalledTime,
		ModifiedTime:     app.ModifiedTime,
		State:            app.State,
		Url:              app.Url,
		VendorName:       app.VendorName,
		VendorUrl:        app.VendorUrl,
		Version:          app.Version,
		Codeless:         app.Codeless,
	}
}
