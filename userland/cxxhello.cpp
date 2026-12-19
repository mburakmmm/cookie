// C++ smoke (libc++ static, musl): containers, algorithms, exceptions,
// std::thread, smart pointers. Unmodified on Linux and Cookie.
#include <algorithm>
#include <iostream>
#include <map>
#include <memory>
#include <stdexcept>
#include <string>
#include <thread>
#include <vector>
int main() {
  std::vector<std::string> v{"stock", "cxx", "at", "el0"};
  std::sort(v.begin(), v.end());
  std::map<std::string, int> m;
  for (auto &s : v) m[s] = s.size();
  int caught = 0;
  try { throw std::runtime_error("boom"); } catch (const std::exception &e) { caught = e.what() == std::string("boom"); }
  int sum = 0;
  std::thread th([&] { for (int i = 0; i < 1000; i++) sum += i; });
  th.join();
  auto p = std::make_unique<int>(42);
  std::cout << "cxxhello:";
  for (auto &s : v) std::cout << ' ' << s;
  std::cout << " map=" << m.size() << " exception=" << caught << " thread=" << sum << " uptr=" << *p << std::endl;
}
