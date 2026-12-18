# Log Inspector · Кто положил сервис?

Фоновый анализ access-логов Nginx на Go. [Требования](ASSIGNMENT.md) · [Результаты проверки](CHECKS.md)

## Запуск на Windows

Нужны Docker Desktop с Linux-контейнерами и PowerShell 7. Все команды выполняются в корне проекта. Для тестов нужны Go 1.26+ и Python 3.10+. При первом запуске нужен интернет для образов и модуля lib/pq. При наличии Go можно заранее выполнить `go mod vendor` для локальной сборки без скачивания модуля внутри Docker.

```powershell
git clone https://github.com/Dimassta/log-inspector.git
cd log-inspector
./stack.ps1 dev up -d --build
./stack.ps1 dev ps
curl.exe http://127.0.0.1:8080/health
python demo.py
```

Скрипт создаёт локальный .env со случайным паролем. Сохраните его при повторных запусках с теми же томами. Проверка demo.py загружает оба примера и сравнивает полный результат с fixtures/expected.json, включая порядок массивов и погрешность 0.000001. Ожидается OK.

## Ручная проверка API

```powershell
$url = 'http://127.0.0.1:8080/jobs'
$j = Invoke-RestMethod -Method Post -Uri "$($url)?filename=access.jsonl" -ContentType application/x-ndjson -InFile fixtures/access.jsonl
Invoke-RestMethod "$url/$($j.id)"
curl.exe "$url/$($j.id)/report"
```

Повторите с invalid.jsonl. На строке 2 отрицательное время. Файл передаётся в теле целиком без multipart. Необязательный filename хранится как метаданные. Имя на диске генерирует сервер.

| Запрос | Результат |
|---|---|
| GET /health | 200, HTTP-сервер отвечает |
| POST /jobs | 202, например `{"id":1}` после сохранения файла и регистрации |
| GET /jobs/{id} | 200, status, размер, даты, при наличии имя и error |
| GET /jobs/{id}/report | 200, [пример](fixtures/expected.json), либо 409 со status |

Ошибки обработчиков имеют поле error, например `{"error":"job not found"}`. Неизвестный id даёт 404, неверный Content-Type 415, ошибка чтения тела 400, внутренний сбой 500. Лимит загрузки MAX_UPLOAD_BYTES по умолчанию 104857600 байт. При превышении 413 может прийти как HTML от Nginx. Неверные маршруты и методы обрабатывает стандартный HTTP-сервер. Ошибка внутри файла переводит задание в failed без частичного отчёта. MAX_LINE_BYTES по умолчанию 65536.

## Устройство

Nginx → одна реплика Go → PgBouncer → PostgreSQL. В общей сети Compose только Nginx и диагностика опубликованы на loopback. Мигратор подключается прямо к db и должен завершиться успешно до запуска app. База и файлы лежат в отдельных томах.

* cmd/server собирает зависимости, запускает HTTP и фиксированный пул горутин. internal/httpapi сохраняет файл, регистрирует queued и будит обработчик.
* internal/storage выбирает строку FOR UPDATE SKIP LOCKED и переводит её в running в одной короткой транзакции. Другой worker пропускает заблокированную строку. Во время чтения файла блокировка уже снята.
* internal/analyzer читает JSON Lines последовательно. Каждое задание имеет свои map маршрутов, IP и минут. После сортировки результат записывается в JSONB вместе со статусом done. При ошибке записывается failed.
* На старте queued и running переходят в failed. Файл нужно загрузить повторно. Вторая реплика нарушит этот порядок. Очистка старых файлов и авторизация не предусмотрены. Используйте локально с синтетическими данными.

## Окружения и остановка

| Профиль | HTTP / диагностика | Worker | Go / PgBouncer | Логи |
|---|---|---:|---|---|
| dev | 8080 / 6060 | 2 | 5 / 4 | debug |
| test | 8081 / 6061 | 1 | 1 / 2 | debug |
| stage | 8082 / 6062 | 2 | 6 / 5 | info |
| prod | 8083 / 6063 | 4 | 8 / 6 | info |

Файлы env/*.env задают разные имена Compose-проектов и тем самым изолируют сети и тома. После сборки dev используйте тот же log-inspector:local.

```powershell
./stack.ps1 test up -d --no-build
python demo.py 8081
./stack.ps1 test down
./stack.ps1 stage up -d --no-build
./stack.ps1 stage down
./stack.ps1 prod up -d --no-build
./stack.ps1 prod down
./stack.ps1 dev down
```

Обычный down сохраняет тома. Флаг -v уничтожает данные окружения. Prod здесь только локальная демонстрация. Подробные эксперименты приведены в [CHECKS.md](CHECKS.md).
