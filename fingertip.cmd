@echo off
rem Start Fingertip from anywhere: add this folder to PATH, then type "fingertip".
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0run.ps1" %*
