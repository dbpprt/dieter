// Leaves the device alone for five seconds. Every Maestro wait keeps reading the
// screen instead, and its scripts have no way to sleep.
const end = Date.now() + 5000;
while (Date.now() < end) {}
