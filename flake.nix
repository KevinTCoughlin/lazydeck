{
  description = "LazyDeck: a terminal UI for Steam devkit fleets";

  # LazyDeck follows Go's supported release line, so use nixpkgs-unstable
  # rather than a stable channel whose Go compiler can lag the module's
  # declared minimum version. flake.lock pins the exact revision.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      # release-please bumps the manifest on every release, so the flake
      # reports the latest release version. The commit is appended as semver
      # build metadata, which `lazydeck version --check` ignores.
      release = (builtins.fromJSON (builtins.readFile ./.release-please-manifest.json)).".";
      version = "${release}+${self.shortRev or self.dirtyShortRev or "dirty"}";
      # Official go1.28rc1 tarballs. Locked nixpkgs still ships Go 1.27 and
      # has no 1.28 package, and go.mod requires go1.28rc1.
      goDist = {
        x86_64-linux = {
          url = "https://dl.google.com/go/go1.28rc1.linux-amd64.tar.gz";
          hash = "sha256-XJLjofMC3hHeYKd7jOeUf1rJrzubQpArEF6kgMzGJmU=";
        };
        aarch64-linux = {
          url = "https://dl.google.com/go/go1.28rc1.linux-arm64.tar.gz";
          hash = "sha256-dUmEGO8z65vDcu3G2ihEqwbms+iN3sW/CVFo75mOHno=";
        };
      };
      mkGo = pkgs: system: pkgs.stdenvNoCC.mkDerivation {
        pname = "go";
        version = "1.28rc1";
        src = pkgs.fetchurl goDist.${system};
        dontConfigure = true;
        dontBuild = true;
        # The linux tarball is a statically linked toolchain under go/.
        installPhase = ''
          runHook preInstall
          mkdir -p "$out"
          cp -a . "$out/"
          runHook postInstall
        '';
        # buildGoModule reads these from the compiler package.
        passthru = {
          inherit (pkgs.go) GOARCH GOOS GO386 CGO_ENABLED;
        };
      };
    in {
      packages = forAllSystems (system:
        let
          pkgs = import nixpkgs { inherit system; };
          go = mkGo pkgs system;
          buildGoModule = pkgs.buildGoModule.override { go = go; };
        in {
          default = buildGoModule {
            pname = "lazydeck";
            inherit version;
            src = self;
            vendorHash = "sha256-K0O/bntbREefkmegIbfoTXsH3IjtaYrTv3JjwXbZb3A=";
            env.CGO_ENABLED = 0;
            # CI runs the complete suite. The Go client cancellation test
            # requires process-group reaping that Nix's build sandbox cannot
            # reliably provide, so avoid making installation depend on that
            # sandbox-specific behavior.
            doCheck = false;

            ldflags = [
              "-s"
              "-w"
              "-X main.version=${version}"
              "-X main.commit=${self.rev or "dirty"}"
              "-X main.builtBy=nix"
            ];

            nativeBuildInputs = [ pkgs.makeWrapper ];

            postInstall = ''
              install -Dm644 docs/lazydeck.1 "$out/share/man/man1/lazydeck.1"
              install -Dm644 completions/lazydeck.bash \
                "$out/share/bash-completion/completions/lazydeck"
              install -Dm644 completions/_lazydeck \
                "$out/share/zsh/site-functions/_lazydeck"
              install -Dm644 completions/lazydeck.fish \
                "$out/share/fish/vendor_completions.d/lazydeck.fish"
              mkdir -p "$out/share/lazydeck"
              cp -r python "$out/share/lazydeck/python"
              rm -rf "$out/share/lazydeck/python/.venv"
              # uv's downloaded Pythons are built for FHS systems and fail
              # to start on NixOS, so point uv at nixpkgs' interpreter.
              wrapProgram "$out/bin/lazydeck" \
                --set LAZYDECK_PYTHON_DIR "$out/share/lazydeck/python" \
                --set-default UV_PYTHON "${pkgs.python3}/bin/python3" \
                --set-default UV_PYTHON_DOWNLOADS never \
                --prefix PATH : "${pkgs.lib.makeBinPath [ pkgs.uv pkgs.openssh pkgs.rsync ]}"
            '';

            meta = {
              description = "Terminal UI for managing Steam devkit fleets";
              homepage = "https://github.com/KevinTCoughlin/lazydeck";
              license = pkgs.lib.licenses.mit;
              mainProgram = "lazydeck";
              platforms = systems;
            };
          };
        });

      devShells = forAllSystems (system:
        let
          pkgs = import nixpkgs { inherit system; };
        in {
          default = pkgs.mkShell {
            # Use the same go1.28rc1 toolchain as go.mod. GOTOOLCHAIN=local
            # keeps `go` from downloading another copy. nixpkgs golangci-lint
            # still tracks Go 1.27 export data, so lint with the mise pin.
            GOTOOLCHAIN = "local";
            packages = [
              (mkGo pkgs system)
              pkgs.uv
              pkgs.just
              pkgs.gopls
              pkgs.ruff
              pkgs.shellcheck
            ];
          };
        });
    };
}
