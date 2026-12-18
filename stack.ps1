param([ValidateSet('dev','test','stage','prod')]$Target='dev')
Set-Location $PSScriptRoot
if (!(Test-Path .env)) { "DB_PASSWORD=$([guid]::NewGuid().ToString('N'))" | Set-Content -Encoding ascii .env }
docker compose --env-file .env --env-file "env/$Target.env" @args
exit $LASTEXITCODE
