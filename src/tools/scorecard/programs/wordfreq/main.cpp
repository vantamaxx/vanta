#include <fstream>
#include <iostream>
#include <sstream>
#include <string>
#include <unordered_map>
int main(int argc, char **argv) {
    std::ifstream in(argv[1]);
    std::stringstream ss;
    ss << in.rdbuf();
    std::string text = ss.str();
    std::unordered_map<std::string, long> counts;
    long total = 0;
    size_t i = 0, n = text.size();
    while (i < n) {
        while (i < n && (text[i] == ' ' || text[i] == '\n')) i++;
        size_t j = i;
        while (j < n && text[j] != ' ' && text[j] != '\n') j++;
        if (j > i) { counts[text.substr(i, j - i)]++; total++; }
        i = j;
    }
    std::string best;
    long best_n = 0;
    for (auto &kv : counts)
        if (kv.second > best_n || (kv.second == best_n && kv.first < best)) { best = kv.first; best_n = kv.second; }
    std::cout << total << " " << counts.size() << " " << best << " " << best_n << "\n";
}
