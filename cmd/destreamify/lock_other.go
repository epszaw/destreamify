//go:build !unix

package main

func lockState(string) (func(), error) { return func() {}, nil }
