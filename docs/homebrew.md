# Публикация DevTask в Homebrew

Homebrew устанавливает `dev-task` из GitHub Releases. Cask в публичном tap
`firkatdavletov/homebrew-tap` выбирает архив для Apple Silicon или Intel,
проверяет его SHA-256 и добавляет ссылку на бинарник в `$(brew --prefix)/bin`.
Go нужен для сборки релиза. Для установки и запуска `dev-task` не нужны Go и
Python. Для рабочих сценариев нужны Git и авторизованный Codex CLI, а для
публикации PR нужен GitHub CLI `gh`.
[Документация Homebrew о создании tap](https://docs.brew.sh/How-to-Create-and-Maintain-a-Tap)

## Собрать и опубликовать релиз

Собирайте релиз на macOS из чистого checkout коммита, который нужно выпустить.
В примере используется тег `v0.1.0` и Go 1.27.x. Перед сборкой запустите
[проверку релиза](../scripts/verify-release.sh).

Для подписи установите в Keychain сертификат `Developer ID Application`, укажите
имя сертификата в переменной `APPLE_SIGNING_IDENTITY` и создайте профиль
`dev-task-notary` командой `xcrun notarytool store-credentials`.
[Инструкция Apple по нотарификации](https://developer.apple.com/documentation/security/customizing-the-notarization-workflow)

Запустите команды в Bash из корня DevTask.

```bash
set -euo pipefail
tag=v0.1.0
out=$(mktemp -d "${TMPDIR:-/tmp}/devtask-release.XXXXXX")

for arch in arm64 amd64; do
  binary="$out/$arch/dev-task"
  archive="$out/dev-task_darwin_$arch.zip"
  mkdir -p "$out/$arch"
  CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" \
    go build -trimpath -o "$binary" ./cmd/dev-task
  codesign --force --options runtime --timestamp \
    --sign "$APPLE_SIGNING_IDENTITY" "$binary"
  zip -j "$archive" "$binary"
  xcrun notarytool submit "$archive" --keychain-profile dev-task-notary --wait
done

shasum -a 256 "$out"/*.zip
```

Убедитесь, что оба архива получили статус `Accepted`. Опубликуйте их в GitHub
Releases из той же Bash-сессии. [Документация `gh release create`](https://cli.github.com/manual/gh_release_create)

```bash
git tag -a "$tag" -m "DevTask $tag"
git push origin "$tag"
gh release create "$tag" "$out"/*.zip --verify-tag --generate-notes
```

## Опубликовать cask

Создайте публичный репозиторий `firkatdavletov/homebrew-tap` и добавьте в него
`Casks/dev-task.rb`. Подставьте SHA-256 обоих опубликованных архивов. Для тега
`v0.1.0` в поле `version` укажите `0.1.0`. Сборка на Go 1.27.x требует macOS 13
Ventura или новее. При смене версии Go проверьте минимальную версию macOS.
[Документация по cask](https://docs.brew.sh/Cask-Cookbook) · [Требования Go 1.27](https://go.dev/doc/go1.27#darwin)

```ruby
cask "dev-task" do
  arch arm: "arm64", intel: "amd64"

  version "0.1.0"
  sha256 arm:   "SHA256_АРХИВА_ARM64",
         intel: "SHA256_АРХИВА_AMD64"

  url "https://github.com/firkatdavletov/DevTask/releases/download/v#{version}/dev-task_darwin_#{arch}.zip"
  name "DevTask"
  desc "Run Codex tasks in isolated Git worktrees"
  homepage "https://github.com/firkatdavletov/DevTask"

  depends_on macos: :ventura

  binary "dev-task"
end
```

После публикации cask проверьте установку и запуск бинарника из Homebrew.

```bash
brew install --cask firkatdavletov/tap/dev-task
"$(brew --prefix)/bin/dev-task" --help
```

## Выпускать обновления

После публикации следующего GitHub Release обновите `version` и обе суммы
`sha256` в `Casks/dev-task.rb`. Пользователи получат новую версию через Homebrew.

```bash
brew update
brew upgrade --cask firkatdavletov/tap/dev-task
```

Сборку, публикацию архивов и обновление tap можно автоматизировать в GitHub
Actions по тегам `v*` через GoReleaser и `homebrew_casks`.
[Документация GoReleaser](https://goreleaser.com/customization/publish/homebrew_casks/)
