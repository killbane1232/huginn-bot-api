# Huginn Bot API

HTTP-сервис для ботов в сети Huginn. К Muninn и пирам он подключается только
через встроенный Go Reticulum (RNS). Боты обращаются к сервису через REST API
с Bearer-токеном. Сервис поднимает один экземпляр Go-ядра, хранит идентичность
и историю в SQLite и обслуживает сообщения, файлы, события, поиск пиров и группы.
При каждом запуске ядро регистрирует Bot API как storage-пир `very_thick`; это
значение зафиксировано в коде и не переопределяется environment-переменными или
ранее сохранённой конфигурацией.

Ядро подключено как Git submodule `third_party/huginn-messenger`, закреплённый
на опубликованном коммите `main` с Go RNS. `make` и Docker используют этот
же gitlink, без автоматического обновления до вершины `main` ядра. Адаптер
`internal/core` загружает C ABI через `dlopen` и передаёт конфигурацию через
`messenger_create_with_config`. При каждом запуске адрес Muninn из окружения
заменяет список серверов в базе. Используйте shared library из той же сборки.
История, очередь доставки и состояния скачивания остаются в SQLite ядра.
База `frontend.sqlite` со стикерами и кэшем Flutter для Bot API не требуется.

## Быстрый запуск

Скопируйте адрес `rns://…` из журнала запуска Muninn. В `MUNINN_ADDR` после
`rns://` должны быть ровно 32 шестнадцатеричные цифры. Для связи с сетью
подготовьте конфигурацию интерфейсов Reticulum. В примере ниже `target_host`
и `target_port` задают доступный TCP-узел RNS. Это может быть узел самого
Muninn или промежуточный узел с маршрутом к нему.

### Docker Compose

```bash
git clone https://github.com/killbane1232/huginn-bot-api.git
cd huginn-bot-api
cp .env.example .env
mkdir -p rns
cp examples/rns-tcp.config rns/config
# Укажите BOT_API_TOKEN, HUGINN_USERNAME и MUNINN_ADDR в .env.
# Укажите target_host и target_port в rns/config.
make docker-up
```

Команда `make docker-up` инициализирует закреплённый submodule и выполняет
`docker compose up --build`. На хосте нужны Git, Make и Docker Compose.
Ядро и Bot API компилируются внутри Docker для целевой архитектуры.

По умолчанию Compose монтирует `./rns` в `/app/data/rns`. Reticulum пишет
состояние рядом с конфигурацией. Внутри контейнера `127.0.0.1` указывает
на сам контейнер. Для TCP-узла на хосте укажите `host.docker.internal`.

База и uploads сохраняются в volume `bot-data`. При запуске контейнер меняет
владельца `/app/data` вместе с вложенным каталогом `rns` на пользователя
`bot` с UID `10001`, затем запускает сервис от его имени. Выделите для бота
отдельный каталог конфигурации.

### Локальная сборка

Понадобятся Go 1.27.4, C-компилятор, Linux, Git и Make.

```bash
make all
mkdir -p data/rns
cp examples/rns-tcp.config data/rns/config
# Укажите target_host и target_port в data/rns/config.
export BOT_API_TOKEN='replace-with-a-long-random-token'
export HUGINN_USERNAME='weather-bot'
export MUNINN_ADDR='rns://<32-hex-destination>'
export HUGINN_RNS_CONFIG="$PWD/data/rns/config"
./build/huginn-bot-api
```

По умолчанию сервис слушает `:8081` и хранит состояние в `data/`. Для удалённых
REST-клиентов используйте HTTPS reverse proxy. Передавайте токен в заголовке
авторизации.

## Конфигурация сети RNS

Без `HUGINN_RNS_CONFIG` используется файл `rns/config` рядом с `HUGINN_DB_PATH`.
Он должен существовать и быть доступен для чтения. Каталог должен быть доступен
для записи состояния Reticulum. Можно объединить секции интерфейсов из
`examples/rns-tcp.config` и `examples/rns-auto.config` в одном файле.
Отдельные Python, `rnsd` и LXMF для работы сервиса не требуются.

AutoInterface обнаруживает соседей в локальном сегменте. Для него запускайте
бота непосредственно на хосте либо с host networking на Linux. Обычная Docker
bridge-сеть не предоставляет multicast-соседей хоста.

### Обновление и сохранность данных

Перед обновлением задайте адрес `rns://…` и подготовьте файл конфигурации.
Если использовали дополнительный Compose-файл для RNS, теперь достаточно
основного `compose.yaml`. Сохраните прежние `HUGINN_DB_PATH`, каталог `rns`,
uploads и volume. Аккаунт, история и группы остаются в `huginn.db`.
Сетевая идентичность хранится в `<HUGINN_DB_PATH>.rns/identity`. Сохраните
этот каталог вместе с базой и конфигурацией. Его удаление создаст новый
сетевой адрес. Для обычного обновления используйте `docker compose up --build -d`.
Команда `docker compose down -v` удаляет данные volume.

## Авторизация

`GET /healthz` открыт для health checks. Все `/api/v1/*` требуют заголовок:

```text
Authorization: Bearer <BOT_API_TOKEN>
```

## Методы

| Метод | Маршрут | Назначение |
|---|---|---|
| `GET` | `/api/v1/me` | Идентичность бота |
| `GET` | `/api/v1/peers?q=` | Известные боту контакты и локальный поиск |
| `GET` | `/api/v1/messages?chat_id=&limit=&offset=` | История чата |
| `POST` | `/api/v1/messages` | Отправить текст |
| `PATCH` | `/api/v1/messages/{message_id}` | Изменить своё сообщение по ID |
| `POST` | `/api/v1/messages/retry` | Повторить сохранённое сообщение с `send_error` |
| `DELETE` | `/api/v1/messages/failed/{message_id}` | Удалить только сообщение с `send_error` |
| `POST` | `/api/v1/files` | Отправить файл (`multipart/form-data`) |
| `GET` | `/api/v1/updates?timeout=25` | Long polling события до 30 секунд |
| `GET` | `/api/v1/groups` | Группы |
| `POST` | `/api/v1/groups` | Создать группу |
| `POST` | `/api/v1/groups/invitations` | Пригласить участника |
| `POST` | `/api/v1/messages/read` | Отметить сообщение прочитанным |

В ядре с локальным поиском `GET /api/v1/me` возвращает имя бота `username`,
адрес устройства RNS в полях `id` и `peer_id` и полный ключ аккаунта `peer_key`
в формате `login:signature`. При переносе прежней базы поле `legacy_peer_id`
содержит старый UUID устройства, пока ядро подтверждает тот же ключ аккаунта.
Это поле предназначено только для переноса настроек.

Список `/peers` у нового бота может быть пустым. Для первого сообщения
запросите у собеседника полный ключ и передайте его в `chat_id`.
Чтобы написать боту, используйте его `peer_key`. Для групп передавайте `uid`.

Успешная отправка возвращает HTTP `200` и
`{"status":"ok","message_id":"...","message":{...}}` после сохранения
сообщения в SQLite ядра. `message_id` совпадает с `message.msg_id`. Это подтверждает локальное сохранение; доставку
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
  -d '{"chat_id":"login:signature","text":"hello"}' \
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

### Редактирование сообщений

Общий API ядра позволяет редактировать **свои** сообщения в личных чатах,
группах и Saved Messages, включая подписи файлов и локально сохранённые
неотправленные сообщения. Файлы, автор, ID и время создания не меняются.
Новые `POST /messages` и `POST /files` возвращают ID для последующего PATCH.

```http
PATCH /api/v1/messages/ORIGINAL_MESSAGE_ID
Authorization: Bearer ...
Content-Type: application/json

{
  "chat_id": "player:signature",
  "text": "Новое описание",
  "reply_markup": {"inline_keyboard": [[{"text": "Карта", "callback_data": "map"}]]},
  "expected_revision": 0,
  "expected_revision_id": ""
}
```

`chat_id` необязателен и проверяется, если указан. Нужен хотя бы `text` или
`reply_markup`; пропущенное поле сохраняет прежнее значение. `reply_markup: null`
или `{"inline_keyboard": []}` убирает кнопки. Пустой текст допустим только у
сообщения с файлом. Ответ содержит `status`, `message_id` и актуальный `message`.

Каждая правка получает `revision`, `revision_id`, `edited_at`. История хранит
только актуальную версию. При доставке в произвольном порядке и при
синхронизации устройств применяется максимум по `(revision, revision_id)`:
сначала счётчик, при равном счётчике — ID лексикографически. Это даёт единый
результат для одновременных офлайн-правок; часы устройств не определяют победителя.
Правки, пришедшие раньше оригинала, сохраняются до его получения. Все изменения
и очередь доставки фиксируются атомарно и переживают перезапуск.

Чтобы не затереть параллельно изменённое сообщение старым черновиком, передайте
`expected_revision` и `expected_revision_id` из прочитанной версии (для исходной
версии — `0` и `""`). Несовпадение возвращает **409**, сообщение остаётся прежним.
Без этих полей PATCH применяется к последней версии, известной серверу.
Чужое сообщение — **403**, неизвестный ID — **404**, неверные поля — **400**.

Событие `message_edited` содержит актуальный объект сообщения в `data` с прежним
`msg_id`. Клиент заменяет содержимое, не добавляя новую строку и уведомление;
при объединении истории/событий также сравнивает пару версии. На обеих сторонах
нужно обновить ядро. Старые клиенты не интерпретируют протокол правок.

### Кнопки под сообщением

`POST /api/v1/messages` принимает `reply_markup.inline_keyboard`: массив строк,
каждая строка — массив кнопок с `text` и `callback_data`. Для файлов тот же
объект передаётся JSON-строкой в multipart-поле `reply_markup` метода
`POST /api/v1/files`.

```json
{
  "chat_id": "login:signature",
  "text": "🗺 Пещера · (2, 9)",
  "reply_markup": {
    "inline_keyboard": [
      [{"text": "👁 Разведать окрестности", "callback_data": "explore:2:9"}],
      [
        {"text": "⬅ Налево", "callback_data": "move:west"},
        {"text": "⬆ Вперёд", "callback_data": "move:north"},
        {"text": "Направо ➡", "callback_data": "move:east"}
      ],
      [{"text": "🗺 Карта", "callback_data": "map:2:9"}]
    ]
  }
}
```

Имена и формат соответствуют callback-кнопкам
[Telegram Bot API](https://core.telegram.org/bots/api#inlinekeyboardbutton):
`text` — видимая подпись, `callback_data` — данные длиной **1–64 байта UTF-8**,
а в ответе данные находятся в `callback_query.data`. Отдельного `subkey` в
Telegram нет: ключ действия и параметры можно кодировать в `callback_data`.
Поддерживаются только callback-кнопки; URL, Web App и другие типы отклоняются
с HTTP `400`. Пустые подписи, строки клавиатуры и неверная длина данных тоже
отклоняются. `{"inline_keyboard":[]}` означает отсутствие кнопок.

Нажатие создаёт зашифрованный ответ автору кнопки с привязкой к исходному
`msg_id`. Бот получает обычное событие `message` через `/api/v1/updates`:

```json
{
  "event": {
    "type": "message",
    "data": {
      "from": "player",
      "chat_id": "player:signature",
      "text": "",
      "timestamp": "2026-12-08T09:00:00Z",
      "msg_id": "unique-press-id",
      "reply_parameters": {"message_id": "original-message-id"},
      "callback_query": {
        "id": "unique-press-id",
        "data": "move:north",
        "button_text": "⬆ Вперёд"
      }
    }
  }
}
```

`button_text` — расширение Huginn для передачи подписи нажатой кнопки.
Это совместимый по именам полей поднабор, а не полный Telegram Update:
отправитель и чат остаются полями сообщения Huginn, идентификаторы — строками;
`answerCallbackQuery` пока не реализован. Каждое нажатие получает отдельный
`callback_query.id`. Для обработки действия используйте `data`, для связи
с исходным сообщением — `reply_parameters.message_id`. Поля расширения
`message_revision` / `message_revision_id` в `callback_query` указывают версию
клавиатуры; нулевая версия может не содержать этих полей. Flutter передаёт
ожидаемую версию в ядро, чтобы нажатие устаревшей строки не выбрало другую кнопку.

У нажавшего ответ скрыт из истории, превью и уведомлений, включая перезапуск
и синхронизацию устройств. При этом он сохраняется в очереди доставки.
Бот видит ответ в событиях и истории; при потере события его можно восстановить
из `/api/v1/messages`. В группе ответ идёт лично автору кнопки.
Клавиатура сохраняется с сообщением и при повторе отправки после `send_error`.
Нужны обновлённые ядро, Bot API и Flutter-клиент; старые клиенты кнопки не показывают.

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
  -F chat_id='login:signature' \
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
Нативные проверки запускают ядро с изолированным конфигом RNS, проверяют
сохранение ошибки, сохранность вложения после перезапуска и удаление
неотправленного сообщения. Успешный повтор проверяется в сетевом тесте.

## Конфигурация

| Переменная | Обязательность / default |
|---|---|
| `BOT_API_TOKEN` | обязательна |
| `HUGINN_USERNAME` | обязательна |
| `BOT_API_ADDR` | `:8081` |
| `HUGINN_CORE_LIBRARY` | `build/libhuginn_messenger.so` |
| `MUNINN_ADDR` | обязательна, `rns://` и 32 шестнадцатеричные цифры |
| `HUGINN_RNS_CONFIG` | `rns/config` рядом с БД, в Compose `/app/data/rns/config` |
| `HUGINN_DB_PATH` | `data/huginn.db` |
| `HUGINN_CHUNK_TTL` | `1w` |
| `BOT_API_UPLOAD_DIR` | `data/uploads` |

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
ядро, проверяет контракт REST API и обмен текстом и файлом между двумя ботами
через настоящий Go RNS Muninn. Сетевой тест также проверяет приглашение в группу,
повтор сохранённой отправки после вступления, защиту от дубликатов, сохранность
идентичности, истории и групп после перезапуска. Версия тестового Muninn закреплена в CI.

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

## Обычные ответы на сообщения

Для любого текста (включая текстовые стикеры) `POST /api/v1/messages` принимает:

```json
{"chat_id":"peer:signature","text":"Ответ","reply_parameters":{"message_id":"original-message-id"}}
```

Для `POST /api/v1/files` тот же объект передаётся JSON-строкой в multipart-поле
`reply_parameters`; подпись и `reply_markup` необязательны. Имена соответствуют
[ReplyParameters Telegram](https://core.telegram.org/bots/api#replyparameters),
но ID сообщения в Huginn — строка. Объект с пустым ID отклоняется с HTTP 400.
Отсутствующее поле или `null` означает обычную отправку без ссылки.

`reply_parameters.message_id` возвращается в сообщении результата отправки,
истории и событиях `message` / `message_edited`. Ссылка сохраняется при retry и
редактировании. Обычные ответы видимы отправителю; скрыты только callback.
Для поддержки требуется ядро с общей отправкой reply и пересборка Bot API.
