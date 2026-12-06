{
  buildGoModule,
  lib,
  ffmpeg-headless,
}:

let
  version = builtins.readFile ./VERSION;
in
buildGoModule rec {
  pname = "srtrelay";
  inherit version;
  env.CGO_ENABLED = 0;
  src = ./.;
  # NAR sha256 of `go mod vendor` output (Go 1.27.4), computed without Nix by a NAR serializer
  # that reproduced the previous hash from main's go.sum; `nix build` reports the value if it differs
  vendorHash = "sha256-8Sr3waF4IUj5dItM3daGmD5eEBrha3BemnHa16vsyOc=";
  nativeCheckInputs = [ ffmpeg-headless ];
  meta = {
    description = "SRT relay server for distributing media streams to multiple clients";
    homepage = "https://github.com/voc/srtrelay";
    platforms = lib.platforms.linux;
    license = lib.licenses.mit;
    maintainers = with lib.maintainers; [
      ischluff
    ];
    mainProgram = "srtrelay";
  };
}
