{
  lib,
  stdenvNoCC,
  buildGoLatestModule,
  pkgsBuildBuild,
  libglycin,
  # Release build: no store references, runs outside Nix.
  forDistribution ? false,
  # The flake's Git metadata: lastModifiedDate, shortRev, dirtyShortRev.
  sourceInfo ? { },
}:

# CGO is off, so Go cross-compiles without a C toolchain.
(buildGoLatestModule.override {
  stdenv = stdenvNoCC;
  go = pkgsBuildBuild.go_latest;
})
  (finalAttrs: {
    pname = "crychic-unwrapped";
    inherit (finalAttrs.passthru.versionInfo) version;

    __structuredAttrs = true;

    src = lib.fileset.toSource {
      root = ../../..;
      fileset = lib.fileset.unions [
        ../../../LICENSE
        ../../../VERSION
        ../../../version.go
        ../../../cmd
        ../../../internal
        ../../../go.mod
        ../../../go.sum
        (lib.fileset.difference ../../../assets ../../../assets/contrib)
      ];
    };

    vendorHash = "sha256-13jc3gUuWS84J9xfjV1NRM/QyBdPOawXpKEElBuj+lA=";
    # Named after go.sum, not the version, which changes every commit: a changed
    # go.sum refetches and fails on a stale vendorHash instead of reusing old modules.
    overrideModAttrs = _: {
      name = "crychic-go-modules-${builtins.substring 0 12 (builtins.hashFile "sha256" ../../../go.sum)}";
    };

    subPackages = [ "cmd/crychic" ];
    # Tests cover internal/... and run once in checks.go-test-* instead of per target.
    doCheck = false;
    tags = [
      "goolm"
      "sqlite_fts5"
    ];
    # What `nsgo build` links in from cmd/crychic/nsgo.yaml.
    ldflags = [
      "-s"
      "-w"
      "-X github.com/nsgo-dev/nsgo/core.appName=Crychic"
      "-X github.com/nsgo-dev/nsgo/core.appID=${finalAttrs.passthru.appID}"
      "-X github.com/nsgo-dev/nsgo/core.appVersion=${finalAttrs.version}"
      "-X github.com/nsgo-dev/nsgo/core.appBuild=${finalAttrs.passthru.versionInfo.buildNumber}"
      "-X github.com/nsgo-dev/nsgo/core.appRelease=1"
      "-X crychic.buildVersion=${finalAttrs.version}"
      "-X github.com/nsgo-dev/nsgo/internal/backend.singleInstance=strict"
    ]
    # Only builds of a clean commit update themselves.
    ++ lib.optionals (!finalAttrs.passthru.versionInfo.development) [
      "-X crychic.buildChannel=${
        if finalAttrs.passthru.versionInfo.channel == "" then
          "release"
        else
          finalAttrs.passthru.versionInfo.channel
      }"
    ]
    ++ lib.optionals (sourceInfo ? shortRev || sourceInfo ? dirtyShortRev) [
      "-X crychic.buildCommit=${sourceInfo.shortRev or sourceInfo.dirtyShortRev}"
    ]
    # Release builds run with the system's glycin, whose version this one is not.
    ++ lib.optionals (!forDistribution && stdenvNoCC.hostPlatform.isLinux) [
      "-X crychic/internal/applog.glycinVersion=${libglycin.version}"
    ]
    ++ lib.optionals stdenvNoCC.hostPlatform.isWindows [ "-H=windowsgui" ];
    env = {
      CGO_ENABLED = "0";
    }
    // lib.optionalAttrs (forDistribution && stdenvNoCC.hostPlatform.isLinux) {
      # nixpkgs' Go defaults to the store's glibc.
      GO_LDSO =
        {
          x86_64-linux = "/lib64/ld-linux-x86-64.so.2";
          aarch64-linux = "/lib/ld-linux-aarch64.so.1";
        }
        .${stdenvNoCC.hostPlatform.system};
    };

    # Not preBuild, which the go-modules derivation also runs.
    postConfigure = ''
      (
        cd cmd/crychic
        export HOME="$TMPDIR"
        export GOCACHE="''${GOCACHE:-$TMPDIR/go-cache}"
        ${lib.getExe finalAttrs.passthru.nsgo} i18n
        # Go vendoring omits the SQLCipher license under engine/. Include it
        # in both the distributed notices and the embedded About page.
        sqliteNotice=../../vendor/github.com/liustack/sqlite/NOTICE.md
        chmod u+w "$sqliteNotice"
        printf "\nSQLCipher\n\n" >> "$sqliteNotice"
        cat ${./SQLCIPHER-LICENSE} >> "$sqliteNotice"
        # Notices follow the GOOS and GOARCH being built.
        ${lib.getExe finalAttrs.passthru.nsgo} licenses -o "$TMPDIR/THIRD_PARTY_NOTICES.txt" -overlay "$TMPDIR/notices"
      )
      # Links the notices into core.ThirdPartyNotices for the About page.
      export GOFLAGS="$GOFLAGS -overlay=$TMPDIR/notices/overlay.json"
    ''
    + lib.optionalString stdenvNoCC.hostPlatform.isWindows ''
      cp ${finalAttrs.passthru.windowsResources} cmd/crychic/crychic_windows.syso
    '';

    # Build platform tools; the host's would need darwin's cctools.
    nativeBuildInputs = lib.optionals forDistribution (
      [ pkgsBuildBuild.removeReferencesTo ]
      ++ lib.optionals stdenvNoCC.hostPlatform.isDarwin [ pkgsBuildBuild.rcodesign ]
    );

    postInstall = ''
      install -Dm644 "$TMPDIR/THIRD_PARTY_NOTICES.txt" "$out/share/licenses/crychic/THIRD_PARTY_NOTICES.txt"
    '';

    postFixup = lib.optionalString forDistribution (
      ''
        for bin in $out/bin/*; do
          for ref in $(grep -aoE "$NIX_STORE/[a-z0-9]{32}-" "$bin" | sort -u); do
            remove-references-to -t "$ref" "$bin"
          done
        done
      ''
      + lib.optionalString stdenvNoCC.hostPlatform.isDarwin ''
        # Rewriting the paths broke the ad-hoc signature.
        for bin in $out/bin/*; do
          rcodesign sign --binary-identifier ${finalAttrs.passthru.appID} "$bin"
        done
      ''
    );

    allowedReferences = if forDistribution then [ ] else null;

    passthru = {
      versionInfo = import ../../lib/version.nix {
        version = lib.trim (builtins.readFile ../../../VERSION);
        lastModifiedDate = sourceInfo.lastModifiedDate or null;
        shortRev = sourceInfo.shortRev or null;
      };

      # The pinned nsgo for the build platform. It depends only on the vendored
      # modules, so every target and source change reuses one build.
      nsgo = pkgsBuildBuild.callPackage ../nsgo/package.nix {
        inherit (finalAttrs) goModules;
      };

      metainfoID = "moe.crychic.crychic";

      windowsResources = pkgsBuildBuild.callPackage ./windows.nix {
        inherit (finalAttrs.passthru) versionInfo;
        target = stdenvNoCC.hostPlatform.config;
      };

      appID = "crychic.moe";

      inherit (finalAttrs.passthru.linuxFiles finalAttrs.passthru.appID) desktopItem metainfo;

      linuxFiles = pkgsBuildBuild.callPackage ./linux.nix {
        unwrapped = finalAttrs.finalPackage;
      };

      releasePrefix = "crychic-${finalAttrs.version}-${stdenvNoCC.hostPlatform.parsed.kernel.name}-${stdenvNoCC.hostPlatform.parsed.cpu.name}";
    };

    meta = {
      description = "Crychic Matrix client";
      license = lib.licenses.agpl3Plus;
      mainProgram = "crychic";
      platforms = lib.platforms.linux ++ lib.platforms.darwin ++ lib.platforms.windows;
    };
  })
