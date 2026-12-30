//go:build !(linux && cgo)

package main

func releaseSIGUSR1ForWebKit() {}
