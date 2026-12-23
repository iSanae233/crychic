{ inputs, lib, ... }:
{
  imports = [
    inputs.treefmt-nix.flakeModule
    inputs.git-hooks.flakeModule
    # Per-system NixOS VM scenarios, kept out of checks because they need KVM.
    {
      transposition.vmTests = { };
      perSystem.options.vmTests = lib.mkOption {
        type = lib.types.lazyAttrsOf lib.types.raw;
        default = { };
      };
    }
  ];

  perSystem =
    {
      config,
      pkgs,
      distribution,
      releaseFiles,
      releaseApps,
      devApps,
      ...
    }:
    let
      inherit (config.packages) crychic crychic-unwrapped;
      goCheck = pkgs.writeShellApplication {
        name = "crychic-go-check";
        runtimeInputs = [
          crychic-unwrapped.go
          pkgs.golangci-lint
        ];
        runtimeEnv.GO_TAGS = lib.concatStringsSep "," crychic-unwrapped.tags;
        text = builtins.readFile ../../scripts/go-check;
      };
      noAiAuthor = pkgs.writeShellApplication {
        name = "crychic-no-ai-author";
        runtimeInputs = [
          pkgs.git
          pkgs.gnugrep
        ];
        text = builtins.readFile ../../scripts/no-ai-author;
      };
      vendorHashRefresh = pkgs.writeShellApplication {
        name = "vendor-hash-refresh";
        runtimeInputs = [
          crychic-unwrapped.go
          pkgs.gnused
        ];
        text = builtins.readFile ../../scripts/vendor-hash-refresh;
      };
    in
    {
      treefmt = {
        projectRootFile = "flake.nix";
        programs = {
          nixfmt.enable = true;
          gofmt.enable = true;
          shfmt = {
            enable = true;
            indent_size = 2;
          };
          ruff-check.enable = true;
          ruff-format.enable = true;
          taplo.enable = true;
        };
        settings.global.excludes = [
          "refs/**"
          "draft/**"
          ".direnv/**"
          "result/**"
          "flake.lock"
        ];
      };

      checks = {
        versions = pkgs.callPackage ./checks/version.nix { };
        publish-feed = pkgs.callPackage ./checks/publish-feed.nix {
          inherit (config.packages) crychic-unwrapped;
          inherit (releaseApps) publish-feed;
        };
        update-manifest = pkgs.callPackage ./checks/update-manifest.nix {
          inherit (config.packages) crychic-unwrapped;
          inherit (releaseApps) sign-updates;
          inherit distribution releaseFiles;
        };
        # internal/spec/*_gen.go must match what the locked spec inputs generate.
        spec-generated =
          pkgs.runCommand "crychic-spec-generated-check"
            {
              nativeBuildInputs = [ config.packages.crychic-unwrapped.go ];
              src = lib.fileset.toSource {
                root = ../..;
                fileset = lib.fileset.unions [
                  ../../go.mod
                  ../../internal/spec
                ];
              };
              MATRIX_SPEC = inputs.matrix-spec-target;
              MATRIX_SPEC_MAIN = inputs.matrix-spec-main;
            }
            ''
              cp -r --no-preserve=mode "$src" work
              cd work/internal/spec
              export HOME="$TMPDIR" GOCACHE="$TMPDIR/go-cache" GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0
              go run ./internal/gen
              if ! diff -ru "$src/internal/spec" .; then
                echo "internal/spec is stale: run go generate ./internal/spec in the dev shell" >&2
                exit 1
              fi
              touch "$out"
            '';
        go-lint = pkgs.callPackage ./checks/go.nix { inherit (config.packages) crychic-unwrapped; } {
          name = "crychic-go-lint-check";
          nativeBuildInputs = [
            pkgs.golangci-lint
            devApps.nilaway
          ];
          checkCommand = ''
            export GOLANGCI_LINT_CACHE="$TMPDIR/golangci-lint-cache"
            golangci-lint run --config ${../../.golangci.yml} --modules-download-mode=vendor ./...
            GOFLAGS="-mod=vendor -tags=$GO_TAGS" nilaway -test=false -include-pkgs=crychic -exclude-pkgs=crychic/internal/locales ./...
          '';
        };
        go-test-ui = pkgs.callPackage ./checks/go.nix { inherit (config.packages) crychic-unwrapped; } {
          name = "crychic-go-test-ui-check";
          checkCommand = ''
            go test -mod=vendor -tags "$GO_TAGS" -ldflags="-w" ./internal/ui
          '';
        };
        go-test-core = pkgs.callPackage ./checks/go.nix { inherit (config.packages) crychic-unwrapped; } {
          name = "crychic-go-test-core-check";
          checkCommand = ''
            # Run heavier packages first so they overlap instead of sitting at the tail.
            mapfile -t rest < <(go list -mod=vendor -tags "$GO_TAGS" ./... | grep -vE '/internal/(ui|matrix|hicli|rtc)$')
            go test -mod=vendor -tags "$GO_TAGS" -ldflags="-w" ./internal/matrix ./internal/hicli ./internal/rtc "''${rest[@]}"
          '';
        };
      }
      // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
        linux-metadata =
          pkgs.runCommand "crychic-linux-metadata-check"
            {
              nativeBuildInputs = [
                pkgs.desktop-file-utils
                pkgs.appstream
              ];
            }
            ''
              desktop-file-validate ${config.packages.crychic-unwrapped.desktopItem}/share/applications/*.desktop
              appstreamcli validate --no-net ${config.packages.crychic-unwrapped.metainfo}/share/metainfo/*.metainfo.xml
              touch $out
            '';
      };

      # One per file in vm/scenarios, which may use the node modules in vm/nodes.
      vmTests = pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux (
        let
          mkCrychicVM = pkgs.callPackage ./vm { inherit crychic; };
          nodes = pkgs.lib.mapAttrs' (
            file: _:
            pkgs.lib.nameValuePair (pkgs.lib.removeSuffix ".nix" file) (import (./vm/nodes + "/${file}"))
          ) (builtins.readDir ./vm/nodes);
        in
        pkgs.lib.mapAttrs' (
          file: _:
          let
            name = pkgs.lib.removeSuffix ".nix" file;
          in
          pkgs.lib.nameValuePair name (
            mkCrychicVM ({ inherit name; } // import (./vm/scenarios + "/${file}") { inherit nodes; })
          )
        ) (builtins.readDir ./vm/scenarios)
      );

      pre-commit.settings.hooks = {
        check-added-large-files.enable = true;
        check-case-conflicts.enable = true;
        check-symlinks.enable = true;
        detect-private-keys.enable = true;
        end-of-file-fixer.enable = true;
        trim-trailing-whitespace = {
          enable = true;
          args = [ "--markdown-linebreak-ext=md" ];
        };
        shellcheck.enable = true;
        check-yaml.enable = true;
        treefmt = {
          enable = true;
          package = config.treefmt.build.wrapper;
        };
        nix-flake-check = {
          enable = true;
          name = "nix flake check";
          entry = "nix flake check --no-build";
          stages = [ "pre-push" ];
          pass_filenames = false;
          always_run = true;
          formatter = false;
        };
        go-check = {
          enable = true;
          name = "go lint and test";
          entry = lib.getExe goCheck;
          stages = [ "pre-push" ];
          pass_filenames = false;
          always_run = true;
          formatter = false;
        };
        no-ai-author = {
          enable = true;
          name = "forbid AI author and co-author";
          entry = lib.getExe noAiAuthor;
          stages = [
            "commit-msg"
            "pre-push"
          ];
          pass_filenames = true;
          always_run = true;
          formatter = false;
        };
      };

      devShells.default = pkgs.mkShell {
        packages =
          with pkgs;
          [
            go
            gopls
            gotools
            golangci-lint
            pkg-config
            git
            config.treefmt.build.wrapper
            vendorHashRefresh
          ]
          ++ crychic.runtimeLibs
          ++ config.pre-commit.settings.enabledPackages;

        CGO_ENABLED = "0";
        GOTOOLCHAIN = "auto";
        MATRIX_SPEC = inputs.matrix-spec-target;
        MATRIX_SPEC_MAIN = inputs.matrix-spec-main;
        MATRIX_SPEC_PROPOSALS = inputs.matrix-spec-proposals;

        shellHook = ''
          if git_dir=$(git rev-parse --path-format=absolute --git-dir 2>/dev/null) \
            && common_dir=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) \
            && [ "$git_dir" = "$common_dir" ]; then
            ${config.pre-commit.installationScript}
          fi
        ''
        + pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
          export LD_LIBRARY_PATH="${pkgs.lib.makeLibraryPath crychic.runtimeLibs}''${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
          export GST_PLUGIN_SYSTEM_PATH_1_0="${
            pkgs.lib.makeSearchPathOutput "lib" "lib/gstreamer-1.0" crychic.gstPlugins
          }''${GST_PLUGIN_SYSTEM_PATH_1_0:+:$GST_PLUGIN_SYSTEM_PATH_1_0}"
          export XDG_DATA_DIRS="${crychic.glycinDataPath}:${crychic.gsettingsPath}''${XDG_DATA_DIRS:+:$XDG_DATA_DIRS}"
          export GIO_EXTRA_MODULES="${crychic.gioModulesPath}''${GIO_EXTRA_MODULES:+:$GIO_EXTRA_MODULES}"
        '';
      };
    };
}
