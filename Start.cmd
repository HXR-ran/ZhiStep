@echo off
setlocal
 title ZhiStep Classroom V0.9.8
cd /d "%~dp0" || goto fail
if /I "%~d0"=="C:" goto blocked
if not exist "ZhiStep.exe" goto missing
 echo Starting ZhiStep from: %CD%
"%~dp0ZhiStep.exe"
 echo Service exited. Check the messages above.
pause
exit /b
:blocked
 echo C drive is not allowed. Extract the entire ZIP to D: or E:.
pause
exit /b 1
:missing
 echo ZhiStep.exe is missing. Extract the entire ZIP first.
pause
exit /b 1
:fail
 echo Cannot access the application directory.
pause
exit /b 1
