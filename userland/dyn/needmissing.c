/* Linked against libmissing.so, which the rootfs does not ship: the loader
 * must report the missing library (exit 127), as on Linux. */
int missing_fn(void);
int main(void) { return missing_fn(); }
