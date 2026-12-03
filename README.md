# Huginn Bot API

Самостоятельный headless HTTP-сервис для ботов в сети Huginn. Поддерживает
HTTP/WebRTC и встроенный Go RNS с собственной доставкой Huginn поверх Reticulum. Сервис поднимает
один экземпляр Go-ядра, хранит его идентичность и историю в SQLite и открывает
авторизованный REST API для сообщений, файлов, событий, пиров и групп.
При каждом запуске ядро регистрирует Bot API как storage-пир `very_thick`; это
значение зафиксировано в коде и не переопределяется environment-переменными или
ранее сохранённой конфигурацией.

Ядро подключено как Git submodule `third_party/huginn-messenger`, закреплённый
на опубликованном коммите `main` с Go RNS. `make` и Docker используют этот
же gitlink, без автоматического обновления до вершины `main` ядра. Адаптер
`internal/core` загружает C ABI через `dlopen` и передаёт конфигурацию через
`messenger_create_with_config` с явным `peer_flag` и списком Muninn. Это позволяет
менять транспорт через ENV без сохранения несовместимых серверов из старой
конфигурации. Используйте shared library из той же сборки.
История, очередь доставки и состояния скачивания остаются в SQLite ядра.
База `frontend.sqlite` со стикерами и кэшем Flutter для Bot API не требуется.

## Быстрый запуск

```bash
git clone https://github.com/killbane1232/huginn-bot-api.git
cd huginn-bot-api
cp .env.example .env
# задайте BOT_API_TOKEN, HUGINN_USERNAME и MUNINN_ADDR
make docker-up
```

При запуске контейнер исправляет владельца persistent volume `/app/data`, а
затем запускает Bot API от непривилегированного пользователя `bot` с UID
`10001`. Это позволяет повторно использовать volume, ранее созданный с
владельцем `root`, без удаления базы и ключей.

`make docker-up` инициализирует закреплённый submodule и запускает `docker compose up --build`.
На хосте нужны Git, Make и Docker Compose; ядро и Bot API компилируются внутри
Docker для целевой архитектуры.

Локальная сборка требует Go 1.27.4, C-компилятор, Linux, Git и Make:

```bash
make all

export BOT_API_TOKEN='replace-with-a-long-random-token'
export HUGINN_USERNAME='weather-bot'
export MUNINN_ADDR='https://your-muninn.example'
./build/huginn-bot-api
```

По умолчанию сервис слушает `:8081` и хранит состояние в `data/`.
Адрес Muninn обязателен в `MUNINN_ADDR` и имеет приоритет над ранее
сохранённым адресом в базе ядра; при смене ENV перезапустите бот. Для production
следует использовать HTTPS reverse proxy и не передавать токен в query string.

## Подключение через RNS

REST API и Bearer-токен остаются прежними. Между ботом, Muninn и пирами работает
встроенный Go Reticulum; Python, отдельный `rnsd` и LXMF не требуются.
`MUNINN_ADDR=rns://<32-hex-destination>` указывает на криптографический адрес
сервиса Muninn. TCP host/port задают только вход в RNS-сеть.

Для локального процесса:

```bash
mkdir -p data/rns
cp examples/rns-tcp.config data/rns/config
# Отредактируйте target_host и target_port в data/rns/config.
export MUNINN_ADDR='rns://<32-hex-destination>'
export HUGINN_RNS_CONFIG="$PWD/data/rns/config"
# BOT_API_TOKEN и HUGINN_USERNAME — как в обычном запуске.
./build/huginn-bot-api
```

Без `HUGINN_RNS_CONFIG` используется `rns/config` рядом с `HUGINN_DB_PATH`.
Файл должен существовать и быть доступен для чтения; каталог должен быть
доступен для записи состояния Reticulum. Это конфигурационный файл RNS, а не
JSON-конфигурация Flutter. Примеры: `examples/rns-tcp.config` и
`examples/rns-auto.config`; секции интерфейсов можно объединить в одном файле.

Для Docker:

```bash
mkdir -p rns
cp examples/rns-tcp.config rns/config
# Отредактируйте TCP-узел и задайте MUNINN_ADDR=rns://... в .env.
make core-update
docker compose -f compose.yaml -f compose.rns.yaml up --build -d
```

Внутри контейнера `127.0.0.1` указывает на сам контейнер. Используйте адрес
доступного TCP-узла; на Docker Desktop для Muninn на хосте подходит
`host.docker.internal`. Overlay монтирует весь `./rns` в `/app/data/rns`, чтобы
Reticulum сохранял своё состояние рядом с конфигом. База и uploads остаются
в прежнем volume `bot-data`.

AutoInterface обнаруживает соседей в локальном сегменте. Для него запускайте
бота непосредственно на хосте либо с host networking на Linux; обычная Docker
bridge-сеть не предоставляет multicast-соседей хоста. Для внешней сети укажите
TCP-интерфейс с маршрутом к тому же Muninn. Автоматический поиск по публичному
каталогу реализован во Flutter; bot-api использует интерфейсы из RNS-конфига.
TURN/STUN относятся к HTTP/WebRTC и не используются транспортом RNS.

### Обновление и сохранность данных

Существующий HTTP URL продолжает работать; обновление не переключает бота на
RNS автоматически. При переходе меняйте адрес и интерфейсы, сохраняя прежний
`HUGINN_DB_PATH`, uploads и volume. Аккаунт, история и группы остаются в
`huginn.db`; RNS-identity сохраняется в `<HUGINN_DB_PATH>.rns/identity`.
Сохраняйте этот каталог вместе с базой и RNS-конфигом: его удаление создаст
новый сетевой RNS-адрес. `docker compose down -v` удаляет данные volume, поэтому
для обычного обновления используйте `up --build -d`.

## Авторизация

`GET /healthz` открыт для health checks. Все `/api/v1/*` требуют заголовок:

```text
Authorization: Bearer <BOT_API_TOKEN>
```

## Методы

| Метод | Маршрут | Назначение |
|---|---|---|
| `GET` | `/api/v1/me` | Идентичность бота |
| `GET` | `/api/v1/peers?q=` | Пиры или поиск пиров |
| `GET` | `/api/v1/messages?chat_id=&limit=&offset=` | История чата |
| `POST` | `/api/v1/messages` | Отправить текст |
| `POST` | `/api/v1/messages/retry` | Повторить сохранённое сообщение с `send_error` |
| `DELETE` | `/api/v1/messages/failed/{message_id}` | Удалить только сообщение с `send_error` |
| `POST` | `/api/v1/files` | Отправить файл (`multipart/form-data`) |
| `GET` | `/api/v1/updates?timeout=25` | Long polling события до 30 секунд |
| `GET` | `/api/v1/groups` | Группы |
| `POST` | `/api/v1/groups` | Создать группу |
| `POST` | `/api/v1/groups/invitations` | Пригласить участника |
| `POST` | `/api/v1/messages/read` | Отметить сообщение прочитанным |

Успешная отправка возвращает HTTP `200` и `{"status":"ok"}` после сохранения
сообщения в SQLite ядра. Это подтверждает локальное сохранение; доставку
получателю нужно отслеживать отдельно.

Если ключи получателя известны, ядро сохраняет сообщение и зашифрованные чанки
одной транзакцией для фоновой доставки, в том числе после перезапуска.
Отсутствие получателя онлайн не мешает постановке в очередь.

Если получатель неизвестен, ответ также успешный, но запись в истории и событие
`message` содержат `send_error: "recipient not found"` и `ttl_seconds`.
Сообщение сохранено локально, чанки ещё не созданы, автоматической доставки
такой записи нет. Для отправки после появления получателя вызовите метод
повтора. Идентификатор `msg_id` доступен в истории и событиях; передавайте его
как `message_id` в методах повтора и удаления.

Ошибки подготовки для известного получателя, чтения вложения и записи БД
возвращаются как HTTP `502` с `{"error":"..."}`. Некорректный запрос получает
HTTP `400`, ошибка авторизации — `401`.

Пример отправки сообщения:

```bash
curl -H "Authorization: Bearer $BOT_API_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"chat_id":"peer-id-or-login:signature","text":"hello"}' \
  http://localhost:8081/api/v1/messages
```

Пример получения следующего события:

```bash
curl -H "Authorization: Bearer $BOT_API_TOKEN" \
  'http://localhost:8081/api/v1/updates?timeout=25'
```

События передаются без изменения полей ядра, включая `send_error` и
`ttl_seconds` внутри `message`. Типы событий: `message`, `peers`, `file_ready`
и `muninn_connection`. При таймауте сервер возвращает `{"event":null}`.

Пример повтора сохранённого сообщения:

```bash
curl -H "Authorization: Bearer $BOT_API_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"message_id":"<msg_id из истории или события>"}' \
  http://localhost:8081/api/v1/messages/retry
```

Успешный повтор возвращает `{"status":"ok","message":{...}}` с обновлённым
сообщением без `send_error`. Его `msg_id` и `timestamp` сохраняются; исходный
TTL доставки отсчитывается с успешного повтора. Если получатель всё ещё
неизвестен или вложение недоступно, возвращается HTTP `502`, а исходная запись
остаётся в истории без изменений. Повтор уже поставленного в очередь сообщения
отклоняется, чтобы не создавать дубликаты.

Удаление сохранённой ошибки:

```bash
curl -X DELETE -H "Authorization: Bearer $BOT_API_TOKEN" \
  'http://localhost:8081/api/v1/messages/failed/<message_id>'
```

Ответ — `{"status":"ok"}`. Ядро сохраняет tombstone, поэтому удалённая запись
не восстанавливается при синхронизации. Метод отклоняет сообщения, уже принятые
в очередь доставки, и отсутствующие записи с HTTP `502`. Вложения автоматически
не удаляются из uploads.

Файл отправляется так:

```bash
curl -H "Authorization: Bearer $BOT_API_TOKEN" \
  -F chat_id='peer-id-or-login:signature' \
  -F caption='report' \
  -F file=@report.pdf \
  http://localhost:8081/api/v1/files
```

Принятые файлы сохраняются с правами `0640` в `BOT_API_UPLOAD_DIR`; путь также
остаётся в локальной истории. Для известного получателя зашифрованные чанки
сохраняются до успешного ответа, и фоновый повтор доставки не зависит от
исходного файла. Для неизвестного получателя сохраняется локальный путь:
файл нужен при ручном повторе, поэтому успешный ответ с сохранённым `send_error`
не приводит к его удалению. Не удаляйте uploads, на которые ссылаются сообщения
с `send_error`. Очистку остальных файлов выполняет оператор.

Проверка адаптера с локально пересобранным ядром:

```bash
make test-native
```

Исправления доставки попадут в следующую сборку Bot API после их включения
в `main` ядра. `make test-native` обновляет и собирает ядро, затем запускает
Go-тесты, включая проверку реального C ABI через `HUGINN_CORE_TEST_LIBRARY`.
Нативные проверки покрывают HTTP-цикл сохранения ошибки, сохранность вложения
после перезапуска, повтор без дубликатов и удаление с защитой сообщений,
уже поставленных в очередь.

## Конфигурация

| Переменная | Обязательность / default |
|---|---|
| `BOT_API_TOKEN` | обязательна |
| `HUGINN_USERNAME` | обязательна |
| `BOT_API_ADDR` | `:8081` |
| `HUGINN_CORE_LIBRARY` | `build/libhuginn_messenger.so` |
| `MUNINN_ADDR` | обязательна, URL с `http://` или `https://` |
| `HUGINN_DB_PATH` | `data/huginn.db` |
| `HUGINN_CHUNK_TTL` | `1w` |
| `BOT_API_UPLOAD_DIR` | `data/uploads` |
| `HUGINN_TURN_ADDR` | пусто |
| `HUGINN_TURN_USER` | пусто |
| `HUGINN_TURN_PASS` | пусто |

Если контейнер завершался с SQLite-ошибкой `unable to open database file (14)`,
пересоберите и перезапустите его:
`make core-update && docker compose up -d --build`. Новый
entrypoint восстановит права существующего `bot-data`; удалять volume не нужно.

## Разработка

```bash
go fmt ./...
go test ./...
make all
make test-native
git diff --check
```

## Docker image

GitHub Actions workflow `.github/workflows/docker-publish.yml` собирает закреплённое
ядро, проверяет прежний HTTP-контракт и обмен текстом/файлом между двумя ботами
через настоящий Go RNS Muninn. Тест также проверяет identity, историю и группы
после перезапуска. Временный Muninn закреплён на опубликованном RNS-коммите.

Docker-образы `linux/amd64` и `linux/arm64` собираются на соответствующих
нативных runners. В PR выполняется сборка без публикации. После push в `main`
workflow публикует общий `ghcr.io/killbane1232/huginn-bot-api:latest` и
неизменяемый тег `sha-<полный-коммит>` только после успеха обеих архитектур.
Для Git-тегов `v*.*.*` также создаётся тег версии.

```bash
make all
make docker-build
make docker-up
```

Эти команды инициализируют записанный gitlink без `--remote` и выводят SHA ядра.
При локальных изменениях внутри подмодуля сборка останавливается. Для прямого
вызова Docker сначала выполните `make core-update`. Обновление ядра делается
явным изменением gitlink и повторной проверкой адаптера.

Интеграционный тест можно запустить с локальным RNS Muninn:

```bash
HUGINN_RNS_MUNINN=/absolute/path/to/muninn \
HUGINN_RNS_BOT="$PWD/build/huginn-bot-api" \
HUGINN_CORE_TEST_LIBRARY="$PWD/build/libhuginn_messenger.so" \
  go test -v -count=1 -timeout 4m ./internal/api -run '^TestRNSBotAPIEndToEnd$'
```
