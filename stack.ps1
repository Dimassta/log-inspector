$Target = $args[0]
if ($Target -notin "dev","test","stage","prod") {throw "Select dev/test/stage/prod"}
$opts = $args[1..($args.Length-1)]
Set-Location $PSScriptRoot
if (!(Test-Path .env)) { "DB_PASSWORD=$([guid]::NewGuid().ToString('N'))" | Set-Content -Encoding ascii .env }
docker compose --env-file .env --env-file "env/$Target.env" @opts
exit $LASTEXITCODE

