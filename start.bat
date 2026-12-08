@echo off
rem Builds the React UI and the Go server, then starts it on http://localhost:8765
cd /d "%~dp0"
if not exist "frontend\node_modules" (
  echo Installing UI dependencies...
  pushd frontend
  call npm install || goto :fail
  popd
)
echo Building the UI...
pushd frontend
call npm run build || goto :fail
popd
echo Building the server...
pushd backend
go build -o ..\voice-bench.exe . || goto :fail
popd
"%~dp0voice-bench.exe" %*
pause
exit /b

:fail
echo Build failed - see the messages above.
pause
