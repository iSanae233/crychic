{
  description = "Development inputs for Crychic, loaded into the dev partition of the root flake";

  inputs = {
    # Both flake modules take nixpkgs from the perSystem `pkgs` of the root flake.
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "";
    };
    git-hooks = {
      url = "github:cachix/git-hooks.nix";
      inputs.nixpkgs.follows = "";
      inputs.flake-compat.follows = "";
    };
    flake-compat = {
      url = "github:NixOS/flake-compat";
      flake = false;
    };
    # The spec release internal/spec targets; bump the tag together with spec.Target.
    matrix-spec-target = {
      url = "github:matrix-org/matrix-spec/v1.20";
      flake = false;
    };
    # The spec's main branch, for sections and newsfragments of the next release.
    matrix-spec-main = {
      url = "github:matrix-org/matrix-spec";
      flake = false;
    };
    # Merged proposals; open ones are only on GitHub.
    matrix-spec-proposals = {
      url = "github:matrix-org/matrix-spec-proposals";
      flake = false;
    };
  };

  outputs = _: { };
}
