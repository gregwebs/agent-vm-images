Smoke := [].{
	greet : Str -> Str
	greet = |name| "Hello, ${name}!"
}

expect Smoke.greet("roc-dev") == "Hello, roc-dev!"
