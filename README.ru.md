# KeldurnPlusLoader

Загрузчик Keldurn Plus для Windows. Проверяет подписанный манифест, скачивает обновления клиента, аддонов и самого загрузчика и запускает `KeldurnPlusGame.exe`. Для запуска нужны установленные данные Keldurn vd-native для Turtle WoW.

## Сборка

Нужны Bash, Go 1.26.3 и Git. Сборка запускает `go vet` и `go test`, при необходимости ставит закреплённую версию `go-winres` в `.build/` и создаёт `dist/KeldurnPlusLoader.exe` и тестовую Linux-версию.

```sh
bash build.sh
```

Если нужный Go не в `PATH`, задайте `GOROOT_BIN` с путём к его папке `bin`. Для сборки под конкретный канал задайте `KELDURN_RELEASE_UPDATE_URL` при сборке. Переменная `KELDURN_UPDATE_URL` при запуске переопределяет этот адрес и позволяет проверить загрузчик локально.

## Подготовка комплекта

Клонируйте `KeldurnPlusAddons` рядом с этим репозиторием и переключите его на проверенный тег или коммит. Аддоны берутся из `addons.sources` в `publish.json`. Для аддонов, которым нужен pfUI, выполните инструкции из README репозитория аддонов.

Из корня загрузчика можно проверить состав комплекта без обращения к серверу:

```sh
addons_revision=$(git -C ../KeldurnPlusAddons rev-parse --short=12 HEAD)
python3 -I publish/keldurn-publish.py --local .build/test-server addons --version "$addons_revision" --dry-run
```

Для своего сервера скопируйте `publish.json` в `publish.local.json` и заполните адрес сайта, SSH и путь к ключу. Передавайте файл через `--config publish.local.json`. Скрипт публикует компоненты `addons`, `game` и `loader`. При публикации игры он берёт Windows-сборку клиента и переименовывает `keldurn-plus.exe` в `KeldurnPlusGame.exe`.

**Ключи.** Манифест подписывается Ed25519. Загрузчик сверяет подпись с открытым ключом из `internal/update/trusted.pub`. Для отдельного тестового канала выполните `keygen` в отдельном клоне загрузчика и пересоберите его. Закрытый ключ хранится локально. Смена открытого ключа требует новой сборки загрузчика.

## Установка

Поместите `KeldurnPlusLoader.exe` в отдельную папку и запустите. Он определит папку данных vd-native или попросит её указать. Клиент хранит аддоны в `state/AddOns`, вывод игры в `logs`, а состояние обновлений в `.keldurn-loader`.

Установки со старым именем загрузчика `KeldurnPlus.exe` обновляют файл под тем же именем. Игра в обоих случаях устанавливается как `KeldurnPlusGame.exe`.
