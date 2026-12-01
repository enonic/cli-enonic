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
	"regexp"
	"strings"
	"time"
)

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
		common.FORCE_FLAG,
	}, common.AUTH_AND_TLS_FLAGS...)),
	Action: func(c *cli.Context) error {
		if err := validateSha512(c); err != nil {
			return cli.NewExitError(err.Error(), 1)
		}

		file, url := ensureURLOrFileFlag(c)

		installApp(c, file, url)

		return nil
	},
}

func installApp(c *cli.Context, file, url string) InstallResult {
	server := common.ServerApis(c)
	req := createInstallRequest(c, file, url, server)

	resp := common.SendRequest(c, req, fmt.Sprintf("Installing \"%s\"", file))

	var result InstallResult
	if server {
		var info ApplicationInfo
		common.ParseResponse(resp, &info)
		result.ApplicationInstalledJson.Application = info.installed()
	} else {
		common.ParseResponse(resp, &result)
	}
	if fail := result.Failure; fail != "" {
		fmt.Fprintln(os.Stderr, fail)
	} else {
		fmt.Fprintln(os.Stderr, "Done")
	}
	fmt.Fprintln(os.Stdout, util.PrettyPrintJSON(result))

	return result
}

func InstallFromFile(c *cli.Context, file string) InstallResult {
	return installApp(c, file, "")
}

func InstallFromUrl(c *cli.Context, url string) InstallResult {
	return installApp(c, "", url)
}

var sha512Hex = regexp.MustCompile(`^[0-9a-f]{128}$`)

// sha512Flag is the --sha512 checksum in the lower case hex XP takes, empty when not given
func sha512Flag(c *cli.Context) string {
	return strings.ToLower(strings.TrimSpace(c.String("sha512")))
}

// validateSha512 refuses a checksum that is not a SHA-512 in hex, or one given without --url: the CLI uploads a
// --file itself, so there is nothing for the server to check
func validateSha512(c *cli.Context) error {
	sha := sha512Flag(c)
	if sha == "" {
		return nil
	}
	if strings.TrimSpace(c.String("url")) == "" {
		return errors.New("--sha512 is the checksum of the application at --url, and needs --url")
	}
	if !sha512Hex.MatchString(sha) {
		return errors.New("--sha512 must be a SHA-512 checksum: 128 hex characters")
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

func createInstallRequest(c *cli.Context, filePath, urlParam string, server bool) *http.Request {
	body := new(bytes.Buffer)
	var baseUrl, contentType string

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
		contentType = writer.FormDataContentType()
		writer.Close()
	} else if urlParam != "" {
		baseUrl = "app/installUrl"
		if server {
			baseUrl = common.ServerApiPath("app", "pull")
		}
		contentType = "application/json"
		params := map[string]string{
			"URL": urlParam,
		}
		if sha := sha512Flag(c); sha != "" {
			params["sha512"] = sha
		}
		json.NewEncoder(body).Encode(params)
	} else {
		panic("Either file or URL is required")
	}

	req := common.CreateRequest(c, "POST", baseUrl, body)
	req.Header.Set("Content-Type", contentType)
	return req
}

type InstallResult struct {
	ApplicationInstalledJson struct {
		Application InstalledApplication
	}
	Failure string
}

type InstalledApplication struct {
	DisplayName      string
	Key              string
	Deletable        bool
	Editable         bool
	Local            bool
	MaxSystemVersion string
	MinSystemVersion string
	ModifiedTime     time.Time
	State            string
	Url              string
	VendorName       string
	VendorUrl        string
	Version          string
}

func (info ApplicationInfo) installed() InstalledApplication {
	app := info.application()
	return InstalledApplication{
		DisplayName:      app.DisplayName,
		Key:              app.Key,
		Local:            app.Local,
		MaxSystemVersion: app.MaxSystemVersion,
		MinSystemVersion: app.MinSystemVersion,
		ModifiedTime:     app.ModifiedTime,
		State:            app.State,
		Url:              app.Url,
		VendorName:       app.VendorName,
		VendorUrl:        app.VendorUrl,
		Version:          app.Version,
	}
}
