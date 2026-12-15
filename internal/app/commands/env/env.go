package env

import (
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/commands/remote"
	"cli-enonic/internal/app/util"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/urfave/cli"
	"golang.org/x/term"
)

// out is where lists go, swapped in tests
var out io.Writer = os.Stdout

func All() []cli.Command {
	return []cli.Command{
		Add,
		Update,
		List,
		Use,
		Current,
		Remove,
	}
}

func exitError(err error) error {
	return cli.NewExitError(err.Error(), 1)
}

func exitErrorf(format string, args ...interface{}) error {
	return cli.NewExitError(fmt.Sprintf(format, args...), 1)
}

// expectArgs shows the command's usage and fails if it was not given n arguments
func expectArgs(c *cli.Context, n int) error {
	if c.NArg() == n {
		return nil
	}
	cli.ShowCommandHelp(c, c.Command.Name)
	return cli.NewExitError("", 1)
}

func readEnvironments() (*remote.EnvironmentsData, error) {
	data, err := remote.ReadEnvironments()
	if err != nil {
		return nil, exitError(err)
	}
	return data, nil
}

func parseEnvUrl(text string) (*remote.MarshalledUrl, error) {
	parsed, err := remote.ParseMarshalledUrl(text)
	if err != nil || !remote.ValidEnvUrl(parsed) {
		return nil, exitErrorf("Invalid url '%s'.", text)
	}
	return parsed, nil
}

var Add = cli.Command{
	Name:      "add",
	Usage:     "Add an environment and make it the active one",
	ArgsUsage: "<name> [<management url>]",
	Description: "Without a url, the name is an Enonic Cloud environment, <account>/<solution>/<environment>: " +
		"https://<account>-<solution>-<environment>-mgmt.enonic.cloud. " +
		"Set " + CLOUD_DOMAIN_VAR + " to use another cloud domain, e.g. enonic-dev.cloud. " +
		"With --no-use, the active environment stays as it is.",
	Flags: []cli.Flag{
		cli.StringFlag{
			Name:  "proxy",
			Usage: "Proxy url for requests to the environment. ENONIC_CLI_HTTP_PROXY overrides it",
		},
		cli.StringFlag{
			Name: "client-id",
			Usage: "Client id 'enonic login' uses for the environment, for an authorization server where the CLI is " +
				"registered under an id of that server's choosing. " + common.CLI_CLIENT_ID_ENV_VAR + " overrides it",
		},
		cli.StringFlag{
			Name: "audience",
			Usage: "API 'enonic login' asks a token for as 'audience', for an authorization server that takes it in " +
				"place of 'resource'. " + common.CLI_AUDIENCE_ENV_VAR + " overrides it",
		},
		cli.BoolFlag{
			Name:  "no-use",
			Usage: "Keep the active environment instead of making the new one active",
		},
	},
	Action: func(c *cli.Context) error {
		if c.NArg() != 1 {
			if err := expectArgs(c, 2); err != nil {
				return err
			}
		}
		name, rawUrl := c.Args().Get(0), c.Args().Get(1)
		if !remote.ValidEnvName(name) {
			return exitErrorf("Invalid environment name '%s'. %s", name, remote.INVALID_ENV_NAME_HINT)
		}
		if rawUrl == "" {
			var err error
			if rawUrl, err = cloudMgmtUrl(name); err != nil {
				return err
			}
		}
		if err := addEnv(c, name, rawUrl); err != nil {
			return err
		}
		if c.Bool("no-use") {
			return nil
		}
		return useEnv(name)
	},
}

const CLOUD_DOMAIN_VAR = "ENONIC_CLI_CLOUD_DOMAIN"
const DEFAULT_CLOUD_DOMAIN = "enonic.cloud"

// cloudMgmtUrl is the management endpoint of the Enonic Cloud environment <account>/<solution>/<environment>
func cloudMgmtUrl(name string) (string, error) {
	if !remote.IsCloudEnvName(name) {
		return "", exitErrorf("'%s' is not an Enonic Cloud environment. Give <account>/<solution>/<environment>, or the management url: enonic env add %s <url>", name, name)
	}
	domain := strings.Trim(strings.TrimSpace(os.Getenv(CLOUD_DOMAIN_VAR)), ".")
	if domain == "" {
		domain = DEFAULT_CLOUD_DOMAIN
	}
	return fmt.Sprintf("https://%s-mgmt.%s", strings.ReplaceAll(name, "/", "-"), domain), nil
}

func addEnv(c *cli.Context, name, rawUrl string) error {
	data, err := readEnvironments()
	if err != nil {
		return err
	}
	if _, exists := data.Environments[name]; exists || name == remote.LOCAL_ENV {
		return exitErrorf("Environment '%s' already exists.", name)
	}
	if other := data.LoginClash(name); other != "" {
		return exitError(remote.LoginClashError(name, other))
	}
	envUrl, err := parseEnvUrl(rawUrl)
	if err != nil {
		return err
	}
	env := remote.Environment{Url: envUrl}
	if rawProxy := c.String("proxy"); rawProxy != "" {
		if env.Proxy, err = parseEnvUrl(rawProxy); err != nil {
			return err
		}
	}
	if c.IsSet("client-id") {
		if env.ClientId = strings.TrimSpace(c.String("client-id")); !remote.ValidLoginSetting(env.ClientId) {
			return exitErrorf("Invalid client id '%s'. It must not be empty or hold spaces.", c.String("client-id"))
		}
	}
	if c.IsSet("audience") {
		if env.Audience = strings.TrimSpace(c.String("audience")); !remote.ValidLoginSetting(env.Audience) {
			return exitErrorf("Invalid audience '%s'. It must not be empty or hold spaces.", c.String("audience"))
		}
	}
	data.Environments[name] = env
	if err := remote.WriteEnvironments(data); err != nil {
		return exitErrorf("Could not save %s: %v", remote.EnvironmentsFile(), err)
	}
	fmt.Fprintf(os.Stderr, "Added environment '%s' (%s)\n", name, envUrl.String())
	return nil
}

var Update = cli.Command{
	Name:      "update",
	Usage:     "Change how 'enonic login' logs in to an environment",
	ArgsUsage: "<name>",
	Description: "An empty value removes the setting: --client-id \"\" logs in with the CLI's own client id again. " +
		"A login made before the change stays as it is until the next 'enonic login'.",
	Flags: []cli.Flag{
		cli.StringFlag{
			Name:  "client-id",
			Usage: "Client id 'enonic login' uses for the environment. " + common.CLI_CLIENT_ID_ENV_VAR + " overrides it",
		},
		cli.StringFlag{
			Name: "audience",
			Usage: "API 'enonic login' asks a token for as 'audience', in place of 'resource'. " +
				common.CLI_AUDIENCE_ENV_VAR + " overrides it",
		},
	},
	Action: func(c *cli.Context) error {
		if err := expectArgs(c, 1); err != nil {
			return err
		}
		name := c.Args().Get(0)
		if !c.IsSet("client-id") && !c.IsSet("audience") {
			return exitErrorf("Nothing to change. Give --client-id or --audience.")
		}
		data, err := readEnvironments()
		if err != nil {
			return err
		}
		env, exists := data.Environments[name]
		if !exists {
			if name == remote.LOCAL_ENV {
				return exitErrorf("The '%s' environment has no settings.", remote.LOCAL_ENV)
			}
			return exitError(remote.UnknownEnvError(name))
		}
		if c.IsSet("client-id") {
			if env.ClientId = strings.TrimSpace(c.String("client-id")); env.ClientId != "" && !remote.ValidLoginSetting(env.ClientId) {
				return exitErrorf("Invalid client id '%s'. It must not hold spaces.", c.String("client-id"))
			}
		}
		if c.IsSet("audience") {
			if env.Audience = strings.TrimSpace(c.String("audience")); env.Audience != "" && !remote.ValidLoginSetting(env.Audience) {
				return exitErrorf("Invalid audience '%s'. It must not hold spaces.", c.String("audience"))
			}
		}
		data.Environments[name] = env
		if err := remote.WriteEnvironments(data); err != nil {
			return exitErrorf("Could not save %s: %v", remote.EnvironmentsFile(), err)
		}
		fmt.Fprintf(os.Stderr, "Changed environment '%s'\n", name)
		return nil
	},
}

var List = cli.Command{
	Name:    "list",
	Aliases: []string{"ls"},
	Usage:   "List environments, marking the active one with *",
	Action: func(c *cli.Context) error {
		if err := expectArgs(c, 0); err != nil {
			return err
		}
		data, err := readEnvironments()
		if err != nil {
			return err
		}
		names := envNames(data)

		// a target that cannot be resolved, e.g. an unknown ENONIC_CLI_ENV, marks none
		var activeName string
		if active, err := remote.ResolveTarget(); err == nil {
			activeName = active.Name
		}
		width := 0
		for _, name := range names {
			width = max(width, len(name))
		}
		for _, name := range names {
			target, err := remote.EnvTarget(name, "")
			if err != nil {
				return exitError(err)
			}
			marker, suffix := " ", ""
			if name == activeName {
				marker = "*"
			}
			if common.HasAccessToken(target) {
				suffix = "  logged in"
			}
			fmt.Fprintf(out, "%s %-*s  %s%s\n", marker, width, name, target.Url.String(), suffix)
		}
		return nil
	},
}

var Use = cli.Command{
	Name:        "use",
	Usage:       "Make an environment the active one",
	ArgsUsage:   "[name]",
	Description: "Without a name, asks which environment to use.",
	Action: func(c *cli.Context) error {
		if c.NArg() == 0 && isInteractive() {
			name, err := selectEnv()
			if err != nil {
				return err
			}
			return useEnv(name)
		}
		if err := expectArgs(c, 1); err != nil {
			return err
		}
		return useEnv(c.Args().First())
	},
}

var isInteractive = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

var promptSelect = util.PromptSelect

// envNames lists the local environment first, then the others by name
func envNames(data *remote.EnvironmentsData) []string {
	names := make([]string, 0, len(data.Environments))
	for name := range data.Environments {
		names = append(names, name)
	}
	sort.Strings(names)
	return append([]string{remote.LOCAL_ENV}, names...)
}

func selectEnv() (string, error) {
	data, err := readEnvironments()
	if err != nil {
		return "", err
	}
	names := envNames(data)
	active := data.Active
	if _, exists := data.Environments[active]; !exists {
		active = remote.LOCAL_ENV
	}
	width := 0
	for _, name := range names {
		width = max(width, len(name))
	}
	options := make([]string, len(names))
	var activeOption string
	for i, name := range names {
		target, err := remote.EnvTarget(name, "")
		if err != nil {
			return "", exitError(err)
		}
		options[i] = fmt.Sprintf("%-*s  %s", width, name, target.Url.String())
		if name == active {
			activeOption = options[i]
		}
	}
	_, index, err := promptSelect(&util.SelectOptions{
		Message:  "Environment to use",
		Options:  options,
		Default:  activeOption,
		PageSize: min(len(options), 10),
	})
	if err != nil {
		return "", exitErrorf("Could not select an environment: %v", err)
	}
	return names[index], nil
}

func useEnv(name string) error {
	data, err := readEnvironments()
	if err != nil {
		return err
	}
	if _, exists := data.Environments[name]; !exists && name != remote.LOCAL_ENV {
		return exitError(remote.UnknownEnvError(name))
	}
	target, err := remote.EnvTarget(name, "")
	if err != nil {
		return exitError(err)
	}
	data.Active = name
	if name == remote.LOCAL_ENV {
		data.Active = ""
	}
	if err := remote.WriteEnvironments(data); err != nil {
		return exitErrorf("Could not save %s: %v", remote.EnvironmentsFile(), err)
	}
	fmt.Fprintf(os.Stderr, "Using environment '%s' (%s)\n", name, target.Url.String())
	return nil
}

var Current = cli.Command{
	Name:  "current",
	Usage: "Show the environment commands run against, and what selected it",
	Action: func(c *cli.Context) error {
		if err := expectArgs(c, 0); err != nil {
			return err
		}
		target, err := remote.ResolveTarget()
		if err != nil {
			return exitError(err)
		}
		label := target.Name
		if label == "" {
			label = target.Url.String()
		}
		fmt.Fprintf(out, "%s (%s), selected by %s\n", label, target.Url.String(), target.Source)
		return nil
	},
}

var Remove = cli.Command{
	Name:      "remove",
	Aliases:   []string{"rm"},
	Usage:     "Remove an environment and its login",
	ArgsUsage: "<name>",
	Action: func(c *cli.Context) error {
		if err := expectArgs(c, 1); err != nil {
			return err
		}
		name := c.Args().First()
		if name == remote.LOCAL_ENV {
			return exitErrorf("The local environment cannot be removed.")
		}
		data, err := readEnvironments()
		if err != nil {
			return err
		}
		if _, exists := data.Environments[name]; !exists {
			return exitError(remote.UnknownEnvError(name))
		}
		delete(data.Environments, name)
		if data.Active == name {
			data.Active = ""
		}
		if err := remote.WriteEnvironments(data); err != nil {
			return exitErrorf("Could not save %s: %v", remote.EnvironmentsFile(), err)
		}
		if _, err := common.RemoveAccessToken(&remote.RemoteData{Name: name}); err != nil {
			return exitErrorf("Could not remove the login to '%s': %v", name, err)
		}
		fmt.Fprintf(os.Stderr, "Removed environment '%s'\n", name)
		return nil
	},
}
