// Command oonfeewrtd is the oonfeeWRT controller.
//
// Configuration comes from the environment (IMPLEMENTATION §11), with flags for
// the same values so a checkout is usable without exporting anything. Secrets
// never come from either: the passphrase is prompted on a terminal, or read
// from a file named by OONFEE_PASSPHRASE_FILE.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/daemon"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

// version is stamped at build time:
//
//	go build -ldflags "-X main.version=$(git describe --tags --always --dirty)"
var version = "dev"
var installKind = ""

// releaseSigningKey is the base64 Ed25519 public key the owner pins at build
// time (D34). Only a release manifest signed by its private key, which never
// enters this repository, can be installed by "Update now":
//
//	go build -ldflags "-X main.releaseSigningKey=<base64 public key>"
var releaseSigningKey = ""

func main() {
	if err := run(); err != nil {
		// The new version this process supervised after an update exited with
		// a status of its own; pass it on unchanged.
		var code exitCode
		if errors.As(err, &code) {
			os.Exit(int(code))
		}
		// The logger may not exist yet when configuration is what failed, so
		// this path writes plainly to stderr rather than assuming one.
		fmt.Fprintln(os.Stderr, "oonfeewrtd:", err)
		os.Exit(1)
	}
}

type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

func run() error {
	cfg, err := daemon.FromEnv()
	if err != nil {
		return err
	}
	return runWithConfig(cfg, os.Args[1:])
}

// runWithConfig keeps flag handling testable. In particular, the container's
// healthcheck path must return before daemon.Open touches the data directory,
// keyring, passphrase file, or database.
func runWithConfig(cfg daemon.Config, args []string) error {
	cfg.Version = version
	cfg.InstallKind = installKind
	cfg.ReleaseSigningKey = releaseSigningKey
	// Read and cleared first, so nothing this process starts inherits it.
	trial := updates.TrialFromEnv()
	if trial != nil {
		cfg.UpdateTrialID = trial.ID
	}
	// The file this process was started from, before anything can replace it.
	running := runningExecutable()
	flags := flag.NewFlagSet("oonfeewrtd", flag.ContinueOnError)
	var (
		showVersion = flags.Bool("version", false, "print the version and exit")
		checkHealth = flags.Bool("healthcheck", false,
			"check the configured controller health endpoint and exit")
		revokeTokens = flags.Bool("revoke-all-api-tokens", false,
			"remove every API token from the stopped controller's database, turn MQTT publishing, Home Assistant "+
				"discovery, AdGuard Home history and SNMP polling off, give discovery a new identifier, and exit; run after "+
				"putting a filesystem backup back")
		logLevel = flags.String("log-level", "info", "debug|info|warn|error")
	)
	flags.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir,
		"data directory (database and keyring); env "+daemon.EnvDataDir)
	flags.StringVar(&cfg.Listen, "listen", cfg.Listen,
		"HTTP bind address; env "+daemon.EnvListen)
	flags.StringVar(&cfg.PassphraseFile, "passphrase-file", cfg.PassphraseFile,
		"read the operator passphrase from this file instead of prompting; env "+
			daemon.EnvPassphraseFile)
	flags.Func("trusted-proxies",
		"comma-separated reverse-proxy addresses or CIDR prefixes whose X-Forwarded-Proto: https counts as TLS; env "+
			daemon.EnvTrustedProxies,
		func(v string) error {
			proxies, err := daemon.ParseTrustedProxies(v)
			cfg.TrustedProxies = proxies
			return err
		})
	if err := flags.Parse(args); err != nil {
		return err
	}

	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if *checkHealth {
		return healthcheck(cfg.Listen)
	}
	if *revokeTokens {
		done, err := daemon.RevokeAllAPITokens(context.Background(), cfg)
		if err != nil {
			return err
		}
		fmt.Printf("removed %d API token(s); the table is empty\n", done.TokensRemoved)
		if done.MQTTPaused {
			fmt.Println("MQTT publishing or Home Assistant discovery was on and is now off; turn it on again in Settings, Integrations")
		}
		if done.AdGuardHistoryPaused {
			fmt.Println("AdGuard Home history polling was on and is now off; turn it on again in Settings, Integrations")
		}
		if done.SNMPPaused {
			fmt.Println("SNMP polling was on and is now off; turn it on again in Settings, Integrations")
		}
		return nil
	}
	level, err := parseLevel(*logLevel)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	// SIGINT and SIGTERM cancel the root context, which is what Serve watches.
	// signal.NotifyContext restores the default disposition on stop, so a second
	// signal during a slow shutdown kills the process — which is the behaviour an
	// operator expects when they press Ctrl-C twice.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// runCtx also ends when the old controller that started this new version
	// goes away.
	runCtx, endRun := context.WithCancel(ctx)
	defer endRun()

	log.Info("oonfeewrtd starting", "version", version, "data_dir", cfg.DataDir)
	files, discard := daemon.UpdateStateFiles(cfg)
	if trial == nil {
		// Before any state is opened: undo an update that stopped mid-swap.
		recovered, err := updates.RecoverInterrupted(cfg.DataDir, version, files, discard, log)
		if err != nil {
			return err
		}
		if recovered.Reexec {
			exe := recovered.Journal.Executable
			log.Warn("starting the previous controller version again after an interrupted update", "executable", exe)
			return syscall.Exec(exe, append([]string{exe}, args...), os.Environ())
		}
	}
	process := daemon.NewProcess(cfg, log)
	defer process.Close()
	for {
		d, err := process.Open(runCtx)
		if err != nil {
			return err
		}
		startWork := func() error {
			if err := d.StartCollector(runCtx, collector.Options{}); err != nil {
				return err
			}
			d.StartMaintenance(runCtx)
			if !d.RouterWritesSuppressed() {
				d.StartNeighbourReconciler(runCtx)
			}
			return nil
		}
		if trial != nil && d.OnUpdateTrial() {
			// On trial: /healthz only, no fleet work, until the old
			// controller records this version healthy and accepts it.
			trial.Watch(func() {
				process.EndUpdateTrial()
				if err := d.AcceptUpdateTrial(runCtx); err != nil {
					log.Error("could not record the controller update outcome", "err", err)
				}
				if err := startWork(); err != nil {
					log.Error("could not start after the update was accepted", "err", err)
					endRun()
					return
				}
				log.Info("controller update accepted; normal work started")
			}, func() {
				log.Warn("the controller that started this version has gone away; stopping")
				endRun()
			})
			trial.Ready(version, d.Addr())
		} else if err := startWork(); err != nil {
			return errors.Join(err, d.Close())
		}
		err = d.Serve(runCtx)
		if errors.Is(err, daemon.ErrRestoreRestart) {
			log.Info("controller restore shutdown completed; reopening restored state")
			continue
		}
		if errors.Is(err, daemon.ErrUpdateHandoff) {
			handoff := &updates.Handoff{
				DataDir: cfg.DataDir, Args: args, Env: os.Environ(), Files: files, Discard: discard,
				Running: running, Probe: trialProbe, Log: log,
			}
			outcome := handoff.Run(ctx)
			if outcome.Reopen {
				log.Info("reopening this version of the controller")
				continue
			}
			if outcome.Err != nil {
				return outcome.Err
			}
			if outcome.ExitCode != 0 {
				return exitCode(outcome.ExitCode)
			}
			break
		}
		if err != nil {
			return err
		}
		break
	}
	log.Info("stopped cleanly")
	return nil
}

func runningExecutable() os.FileInfo {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil
	}
	info, err := os.Lstat(exe)
	if err != nil {
		return nil
	}
	return info
}

func parseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return 0, errors.New("log level must be one of debug, info, warn, error")
	}
	return l, nil
}
