import argparse
import hashlib
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tempfile
from urllib.request import urlopen
from zipfile import ZipFile


PROJECT = Path(__file__).resolve().parent
REPO = PROJECT.parent
CACHE = REPO / ".build" / "forever-xp-dotnet"
SDK_VERSION = "10.0.404"
SDK_HASH = "330ddd2665b43cd2e428216a0d8ea1ac7bb19b5434fdc530e62010dc3b52823a620bf95489d628e1ed6f5122401793ee4887cca4a019122361a1231497f632ee"
WINDOWS_SDK_VERSION = "10.0.26100.9457"
WINDOWS_SDK_HASH = {
    "x64": "fe318b5604abb4dc331604f9e7914fdd8b8849892bfac3288f92a43b0c1393e56549cf53968128a2c6270b13c2de3ec671f4b2545dd60ce193449737573e901a",
    "x86": "59c6fd53896d40c501f0da88f00a6279f26994305c50182880e50c6efd7d5932592aa332f15a2a91e03c913d566cc278a6cfc1abe8e6a3438bef0097c7c7cfbe",
    "arm64": "3ba8be6cb2fd8638da96d232d98b033ca3d35ded1613dfbcef75003f75e88e7c872b42392572d35f028d30d46fddaf68f70377dd0b7d4747ce248172631b2163",
}
VC_DOWNLOAD = "https://download.visualstudio.microsoft.com/download/pr"
VC_TOOLS_RELEASE = "68398668-2749-47a9-a7be-0f777acfa4bf"
VC_CRT_RELEASE = "67cf767c-5e71-47c2-a54a-cd5631e28942"
VC_HASH = {
    "x64": (
        "fb0eb9097fcac86ae264917fa543aecb6ab88c6656f29d912de56bfde802c541",
        "f01f701a7bcd9587a340898c851424f6a52bb913a70c185ff0d5bf0288c5831a",
        "9135b03c0df53c7a0aa9bef7230a1c2ff4263a0ee7baa7e419d034f484f6bb56",
    ),
    "x86": (
        "e499fd14980d689529493bee2341c13b9db50637fd3df03ceb146024174c1d53",
        "e4dc8ef4551d621501295d2175c890788368d8f8a218401c7c96405d31cb8e41",
        "d29d5bd117b1b3a4485a9172d57180417adcb47e004d492b47e031d4c2933dd5",
    ),
    "arm64": (
        "471d30fd528753f375b233749648bda09078f79722d48b411279014b71bb7910",
        "ba1aeca6d6470d2b3b318ec7bffb3e61f9a736cfb76d8a7d18e004a8e7c26651",
        "57ece91747be72fdd9ed0c39b83225011c8afba6b6f616a23ace54d0522f79e9",
    ),
}


def digest(path, algorithm):
    with path.open("rb") as contents:
        return hashlib.file_digest(contents, algorithm).hexdigest()


def download(url, name, expected, algorithm):
    path = CACHE / name
    if path.is_file() and digest(path, algorithm) == expected:
        return path

    print(f"Downloading {name}", flush=True)
    with tempfile.NamedTemporaryFile(dir=CACHE, delete=False) as partial:
        temporary = Path(partial.name)
    try:
        with urlopen(url, timeout=60) as response, temporary.open("wb") as output:
            shutil.copyfileobj(response, output)
        if digest(temporary, algorithm) != expected:
            raise ValueError(f"Checksum mismatch for {name}")
        temporary.replace(path)
    finally:
        temporary.unlink(missing_ok=True)
    return path


def extract_members(archive_path, target, prefixes, libraries_only=False):
    with ZipFile(archive_path) as archive:
        for member in archive.infolist():
            match = next(((prefix, strip) for prefix, strip in prefixes
                          if member.filename.casefold().startswith(prefix)), None)
            if match is None or member.is_dir():
                continue
            path = PurePosixPath(member.filename)
            if libraries_only and path.suffix.casefold() != ".lib":
                continue
            relative = path.parts[match[1]:]
            if not relative or any(part == ".." or "\\" in part or ":" in part for part in relative):
                raise ValueError(f"Unexpected path in {archive_path.name}")
            destination = target.joinpath(*relative)
            destination.parent.mkdir(parents=True, exist_ok=True)
            with archive.open(member) as contents, destination.open("wb") as output:
                shutil.copyfileobj(contents, output)


def prepare_dotnet():
    sdk = CACHE / f"dotnet-{SDK_VERSION}"
    receipt = sdk / "prepared.txt"
    dotnet = sdk / "dotnet.exe"
    if (receipt.is_file() and receipt.read_text(encoding="ascii") == SDK_HASH
            and dotnet.is_file() and (sdk / "sdk" / SDK_VERSION / "dotnet.dll").is_file()):
        return dotnet

    name = f"sdk-{SDK_VERSION}-win-x64.zip"
    url = f"https://builds.dotnet.microsoft.com/dotnet/Sdk/{SDK_VERSION}/dotnet-{name}"
    with ZipFile(download(url, name, SDK_HASH, "sha512")) as archive:
        archive.extractall(sdk)
    receipt.write_text(SDK_HASH, encoding="ascii")
    return dotnet


def prepare_linker(arch):
    target = CACHE / "vc-14.44"
    linker = target / "bin" / "Hostx64" / arch / "link.exe"
    libraries = target / "lib" / arch
    receipt = target / f"prepared-{arch}.txt"
    hashes = VC_HASH[arch]
    if (receipt.is_file() and receipt.read_text(encoding="ascii").splitlines() == list(hashes)
            and linker.is_file() and (libraries / "oldnames.lib").is_file()):
        return linker, libraries

    title = "ARM64" if arch == "arm64" else arch
    vc_path = "contents/vc/tools/msvc/14.44.35207/"
    components = (
        (VC_TOOLS_RELEASE, f"Tools.HostX64.Target{arch.upper()}", f"bin/hostx64/{arch}/"),
        (VC_CRT_RELEASE, f"CRT.{title}.Desktop", f"lib/{arch}/"),
        (VC_CRT_RELEASE, f"CRT.{title}.Store", f"lib/{arch}/"),
    )
    for (release, component, prefix), expected in zip(components, hashes):
        name = f"Microsoft.VC.14.44.17.14.{component}.base.vsix"
        bundle = download(f"{VC_DOWNLOAD}/{release}/{expected}/{name}", name, expected, "sha256")
        extract_members(bundle, target, ((vc_path + prefix, 5),), libraries_only=prefix.startswith("lib/"))
    receipt.write_text("\n".join(hashes) + "\n", encoding="ascii")
    return linker, libraries


def prepare_windows_sdk(arch):
    target = CACHE / f"winsdk-{WINDOWS_SDK_VERSION}"
    um, ucrt = target / "um" / arch, target / "ucrt" / arch
    expected = WINDOWS_SDK_HASH[arch]
    receipt = target / f"prepared-{arch}.txt"
    if (receipt.is_file() and receipt.read_text(encoding="ascii") == expected
            and (um / "kernel32.lib").is_file() and (ucrt / "ucrt.lib").is_file()):
        return um, ucrt

    package = f"microsoft.windows.sdk.cpp.{arch}"
    url = f"https://api.nuget.org/v3-flatcontainer/{package}/{WINDOWS_SDK_VERSION}"
    archive = download(f"{url}/{package}.{WINDOWS_SDK_VERSION}.nupkg", package + ".nupkg", expected, "sha512")
    extract_members(archive, target, ((f"c/um/{arch}/", 1), (f"c/ucrt/{arch}/", 1)), libraries_only=True)
    receipt.write_text(expected, encoding="ascii")
    return um, ucrt


def publish(dotnet, arch, repository, no_restore, target):
    linker, libraries = prepare_linker(arch)
    um, ucrt = prepare_windows_sdk(arch)
    rid = f"win-{arch}"
    build = CACHE / "build" / rid
    environment = dict(os.environ,
        DOTNET_CLI_HOME=str(CACHE / "cli-home"),
        DOTNET_CLI_TELEMETRY_OPTOUT="1",
        NUGET_PACKAGES=str(CACHE / "nuget"),
        PATH=os.pathsep.join((str(linker.parent), os.environ["PATH"])),
        LIB=os.pathsep.join(map(str, (libraries, um, ucrt))),
    )
    with tempfile.TemporaryDirectory(dir=CACHE, prefix=f"publish-{rid}-") as temporary:
        command = [dotnet, "publish", PROJECT / "ForeverXp.Setup.csproj", "--configuration", "Release",
                   "--runtime", rid, "--artifacts-path", build, "--output", temporary,
                   "-p:IlcUseEnvironmentalTools=true", "-p:NativeDebugSymbols=false", f"-p:CppLinker={linker}"]
        if repository:
            command.append(f"-p:SetupUpdateRepository={repository}")
        command += ["--no-restore"] if no_restore else ["--source", "https://api.nuget.org/v3/index.json"]
        subprocess.run(command, cwd=PROJECT, env=environment, check=True)
        shutil.copyfile(Path(temporary) / "forever-xp-setup.exe", target)


def publish_file(source, destination):
    destination.parent.mkdir(parents=True, exist_ok=True)
    # Create the release file under its final directory so it inherits that directory's access.
    with tempfile.NamedTemporaryFile(dir=destination.parent, delete=False) as release:
        staged = Path(release.name)
    try:
        shutil.copyfile(source, staged)
        staged.replace(destination)
    finally:
        staged.unlink(missing_ok=True)
    print(f"{destination}\nSHA-256 {digest(destination, 'sha256')}")


def main():
    parser = argparse.ArgumentParser(description="Build portable Forever XP Setup executables with Native AOT.")
    targets = parser.add_mutually_exclusive_group()
    targets.add_argument("--arch", choices=WINDOWS_SDK_HASH, help="Build one architecture, x64 by default.")
    targets.add_argument("--release", action="store_true", help="Package all Windows assets for GitHub Releases.")
    parser.add_argument("--update-repo", metavar="OWNER/REPO", help="Embed the public GitHub Releases channel.")
    parser.add_argument("--no-restore", action="store_true", help="Reuse the previous NuGet restore for each architecture.")
    args = parser.parse_args()
    if os.name != "nt":
        parser.error("Run this build on Windows.")
    if args.update_repo is not None and (
        not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}", args.update_repo)
        or args.update_repo.split("/")[1] in (".", "..")
    ):
        parser.error("Use a GitHub repository in OWNER/REPO form.")
    if args.release and not args.update_repo:
        parser.error("GitHub release assets need --update-repo OWNER/REPO.")

    CACHE.mkdir(parents=True, exist_ok=True)
    dotnet = prepare_dotnet()
    architectures = tuple(WINDOWS_SDK_HASH) if args.release else (args.arch or "x64",)
    with tempfile.TemporaryDirectory(dir=CACHE, prefix="setup-assets-") as staging:
        stage = Path(staging)
        files = {}
        for arch in architectures:
            executable = stage / f"forever-xp-setup-win-{arch}.exe"
            publish(dotnet, arch, args.update_repo, args.no_restore, executable)
            files[arch] = executable
        for arch, executable in files.items():
            destination = (REPO / "dist" / "setup-release" / executable.name if args.release else
                           REPO / "dist" / f"setup-win-{arch}" / "forever-xp-setup.exe")
            publish_file(executable, destination)


if __name__ == "__main__":
    main()
