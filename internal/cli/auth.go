package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mondaycom/mcli/internal/auth"
	"github.com/mondaycom/mcli/internal/config"
	"github.com/mondaycom/mcli/internal/errs"
	"github.com/mondaycom/mcli/internal/secrets"
)

// newAuthCmd returns the 'mcli auth' parent command.
func newAuthCmd() *cobra.Command {
	authCmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage mcli authentication",
	}
	authCmd.AddCommand(newAuthLoginCmd())
	authCmd.AddCommand(newAuthLogoutCmd())
	authCmd.AddCommand(newAuthStatusCmd())
	return authCmd
}

// resolveConfigDir returns the config directory to use.
// When globals.Config is set it uses the directory that contains the config file;
// otherwise it returns the directory of config.DefaultPath().
func resolveConfigDir() string {
	if globals.Config != "" {
		return filepath.Dir(globals.Config)
	}
	return filepath.Dir(config.DefaultPath())
}

// resolveConfigPath returns the effective config file path.
func resolveConfigPath() string {
	if globals.Config != "" {
		return globals.Config
	}
	return config.DefaultPath()
}

// printAuthResult writes an auth operation result per ADR-002 output rules.
// In JSON mode (or non-TTY) it writes JSON to stdout; in pretty mode it writes
// msg to cmd.OutOrStdout().
func printAuthResult(cmd *cobra.Command, payload any, msg string) error {
	mode, err := resolveOutputMode(os.Stdout, globals, configOutputMode())
	if err != nil {
		return err
	}
	if mode == ModeJSON {
		data, mErr := json.Marshal(payload)
		if mErr != nil {
			return errs.Internal("marshal output: %v", mErr)
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), msg)
	return err
}

// browserOAuth is a provider seam for local protocol tests; app credentials are never bundled.
var browserOAuth = auth.Monday
var openLoginBrowser = auth.OpenBrowser

// newAuthLoginCmd returns the browser and API-token login command.
func newAuthLoginCmd() *cobra.Command {
	var tokenFlag, storeFlag, clientID string
	var secretStdin, noBrowser bool
	var callbackPort int
	cmd := &cobra.Command{
		Use: "login", Short: "Log in through your browser, or store an API token with --token",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tokenFlag != "" && (clientID != "" || secretStdin || noBrowser || cmd.Flags().Changed("callback-port")) {
				return errs.Usage("--token cannot be combined with browser login flags")
			}
			if tokenFlag == "" && globals.NoInput {
				return errs.Usage("browser login is unavailable with --no-input")
			}
			if cmd.Flags().Changed("token") && tokenFlag == "" {
				return errs.Usage("--token must not be empty")
			}
			if callbackPort < 0 || callbackPort > 65535 {
				return errs.Usage("--callback-port must be between 0 and 65535")
			}
			cfg, err := config.Load(resolveConfigPath())
			if err != nil {
				return errs.Internal("load config: %v", err)
			}
			backend := config.SecretBackend(storeFlag)
			if !cmd.Flags().Changed("store") && cfg.SecretStore != "" {
				backend = cfg.SecretStore
			}
			st, err := secrets.Open(backend, resolveConfigDir())
			if err != nil {
				return err
			}
			if err = st.Available(); err != nil {
				return err
			}
			var credential secrets.Credential
			if tokenFlag != "" {
				credential = secrets.Credential{Method: "api_token", AccessToken: tokenFlag}
			} else {
				// Read a prior app identity without holding the refresh lock while the user logs in.
				if cfg.SecretStore != "" {
					old, openErr := secrets.Open(cfg.SecretStore, resolveConfigDir())
					if openErr != nil {
						return openErr
					}
					existing, readErr := secrets.ReadCredential(old)
					if readErr == nil && existing.Method == "oauth" {
						credential = existing
					}
					if readErr != nil && !isMissingCredential(readErr) {
						return readErr
					}
				}
				if clientID != "" && clientID != credential.ClientID {
					credential = secrets.Credential{ClientID: clientID}
				}
				if secretStdin {
					data, readErr := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 65537))
					if readErr != nil {
						return errs.Usage("cannot read client secret from stdin")
					}
					if len(data) > 65536 {
						return errs.Usage("client secret input exceeds 64 KiB")
					}
					credential.ClientSecret = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
					if credential.ClientSecret == "" {
						return errs.Usage("client secret from stdin is empty")
					}
				}
				if credential.ClientID == "" || credential.ClientSecret == "" {
					return errs.Usage("initial OAuth login requires --client-id and --secret-stdin")
				}
				credential, err = browserOAuth().Login(cmd.Context(), credential, auth.BrowserOptions{Port: callbackPort, NoBrowser: noBrowser, Progress: cmd.ErrOrStderr(), Open: openLoginBrowser})
				if err != nil {
					return err
				}
			}
			unlock, err := auth.Lock(cmd.Context(), backend, resolveConfigDir())
			if err != nil {
				return err
			}
			defer unlock()
			// Preserve preferences changed while browser authorization was in progress.
			cfg, err = config.Load(resolveConfigPath())
			if err != nil {
				return errs.Internal("load config: %v", err)
			}
			// Store the complete record only after successful authorization.
			previous, previousErr := st.Get()
			if previousErr != nil && !isMissingCredential(previousErr) {
				return previousErr
			}
			if err = secrets.WriteCredential(st, credential); err != nil {
				return err
			}
			cfg.SecretStore = backend
			if err = config.Save(resolveConfigPath(), cfg); err != nil {
				if previousErr == nil {
					_ = st.Put(previous)
				} else {
					_ = st.Delete()
				}
				return errs.Internal("save config: %v", err)
			}
			return printAuthResult(cmd, map[string]any{"backend": string(backend), "stored": true, "method": credential.Method}, fmt.Sprintf("Credential stored in %s (%s)", backend, credential.Method))
		},
	}
	cmd.Flags().StringVar(&tokenFlag, "token", "", "monday.com API token to store instead of browser login")
	cmd.Flags().StringVar(&clientID, "client-id", "", "your Monday OAuth app client ID (reuses stored ID when omitted)")
	cmd.Flags().BoolVar(&secretStdin, "secret-stdin", false, "read your app client secret from stdin and store it securely")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the login URL without opening the browser")
	cmd.Flags().IntVar(&callbackPort, "callback-port", 0, "loopback callback port (0 selects an available port)")
	cmd.Flags().StringVar(&storeFlag, "store", string(config.BackendKeychain), "secret backend: keychain or file (defaults to current backend)")
	return cmd
}

func isMissingCredential(err error) bool {
	e, ok := errors.AsType[*errs.Error](err)
	return ok && e.Code == errs.CodeNotFound
}

// newAuthLogoutCmd returns the 'mcli auth logout' subcommand.
func newAuthLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove stored credentials locally",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath()
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return errs.Internal("load config: %v", err)
			}
			if cfg.SecretStore == "" {
				return errs.NotFound("no token stored")
			}

			unlock, lockErr := auth.Lock(cmd.Context(), cfg.SecretStore, resolveConfigDir())
			if lockErr != nil {
				return lockErr
			}
			defer unlock()
			st, err := secrets.Open(cfg.SecretStore, resolveConfigDir())
			if err != nil {
				return err
			}
			if err := st.Delete(); err != nil {
				return errs.Internal("delete token: %v", err)
			}

			cfg.SecretStore = ""
			if err := config.Save(cfgPath, cfg); err != nil {
				return errs.Internal("save config: %v", err)
			}

			return printAuthResult(cmd,
				map[string]any{"stored": false},
				"Token removed",
			)
		},
	}
}

// newAuthStatusCmd returns the 'mcli auth status' subcommand.
// This command MUST NEVER print or log the token value.
func newAuthStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the active secret backend and whether a token is stored",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath()
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return errs.Internal("load config: %v", err)
			}

			if cfg.SecretStore == "" {
				return printAuthResult(cmd,
					map[string]any{"backend": nil, "stored": false},
					"No token stored",
				)
			}

			st, err := secrets.Open(cfg.SecretStore, resolveConfigDir())
			if err != nil {
				return err
			}

			credential, getErr := secrets.ReadCredential(st)
			stored := getErr == nil
			if getErr != nil {
				e, ok := errors.AsType[*errs.Error](getErr)
				if ok && e.Code == errs.CodeNotFound {
					stored = false
				} else {
					return errs.Auth("check token: %v", getErr)
				}
			}

			payload := map[string]any{"backend": string(cfg.SecretStore), "stored": stored}
			if stored {
				payload["method"] = credential.Method
				if credential.Method == "oauth" {
					payload["expires_at"] = credential.ExpiresAt
					payload["expired"] = !time.Now().Before(credential.ExpiresAt)
				}
			}
			return printAuthResult(cmd, payload, fmt.Sprintf("Backend: %s, stored: %v, method: %s, expires: %v", cfg.SecretStore, stored, credential.Method, payload["expires_at"]))
		},
	}
}
