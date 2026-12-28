# Автообновление (internal/updater)

Безопасное обновление единого бинарника из релизов GitHub
(`mvtataurov-tech/workplace`): проверка версии, загрузка ассета,
проверка цифровой подписи minisign, атомарная замена и откат при
неудачном старте новой версии.

## Как работает

1. `CheckForUpdate(currentVersion)` запрашивает
   `https://api.github.com/repos/mvtataurov-tech/workplace/releases/latest`
   и сравнивает semver-теги. Нерелизная версия (`dev`) считается старее
   любого релиза.
2. `ApplyUpdate(release)`:
   - выбирает ассет `<имя бинарника>-<os>-<arch>[.exe]`
     (например `workplace-web-linux-amd64`, `workplace-web-windows-amd64.exe`)
     и парную подпись `<ассет>.minisig`. Переименовывать скачанный файл не
     нужно: работают и `workplace-web`, и `workplace-web-linux-amd64`;
   - проверяет подпись через `github.com/jedisct1/go-minisign`
     встроенным публичным ключом — без валидной подписи бинарник не меняется;
   - заменяет бинарник через `github.com/inconshreveable/go-update`:
     текущий файл переименовывается в `<бинарник>.old`, новый устанавливается
     на его место с сохранением прав;
   - пишет маркер `<бинарник>.update-pending` (версии, число попыток запуска).
3. Откат при старте (`CheckStartup` — до чтения конфигурации):
   - первый запуск новой версии фиксирует попытку в маркере;
   - после успешной инициализации `ConfirmStartup` удаляет маркер и `.old`;
   - если новая версия упала до подтверждения (panic, ошибка конфигурации),
     следующий запуск восстанавливает `.old`, пишет ошибку в лог и
     перезапускает старую версию (`Restart`).

Ограничение: откат срабатывает, когда новая версия хотя бы запускается.
Бинарник, который ОС не может исполнить вовсе (не та архитектура,
отсутствующие библиотеки), восстанавливается вручную из `.old`.

## API

- `GET /api/v1/updater/check` — `{update_available, current_version, release}`;
- `POST /api/v1/updater/apply` — перечитывает релиз с GitHub (не принимает
  данные от клиента), применяет обновление, публикует событие
  `update_applied`; ответ `{ok, updated, version, restart_required}`.

## Подготовка релиза

1. Сгенерируйте ключ подписи (один раз, храните секретный ключ офлайн):

   ```sh
   minisign -G -p workplace.pub -s workplace.key
   ```

2. Вставьте публичный ключ (вторая строка `workplace.pub`) в сборку:

   ```sh
   go build -ldflags "\
     -X github.com/mvtataurov-tech/workplace/internal/version.Version=v1.2.3 \
     -X github.com/mvtataurov-tech/workplace/internal/updater.DefaultPublicKey=<строка ключа>" \
     -o workplace-web-linux-amd64 ./cmd/workplace-web
   ```

   Пустой ключ запрещает обновление (fail-closed): бинарник без ключа
   не применяет обновления.

3. Подпишите каждый ассет и приложите `.minisig` к релизу:

   ```sh
   minisign -Sm workplace-web-linux-amd64 -s workplace.key
   ```

   Имена ассетов: `workplace-<os>-<arch>[.exe]` и `<ассет>.minisig`
   (для десктопа — `workplace-desktop-<os>-<arch>[.exe]`).

## Тесты

- Юнит: `go test ./internal/updater/` — мок GitHub API (httptest),
  фейковые ключи и подписи minisign, сценарии отката.
- Интеграционный: `make test-integration` — настоящие бинарники
  (`tests/integration/testdata/updater-helper`): успешное обновление,
  panic новой версии и ошибка конфигурации с восстановлением `.old`.